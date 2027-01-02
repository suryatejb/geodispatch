package raftnode

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"

	"github.com/suryatejb/geodispatch/internal/assign"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// Transport sends Raft's messages to the other replicas. Send must not block for long:
// a message it can't deliver is dropped. Raft makes up for lost appends and heartbeats
// by sending again, and for a lost vote by a new election, but not for a proposal a
// follower forwards to the leader: a lost one is never applied, and its caller's wait
// ends without a result.
type Transport interface {
	Send(msgs []*pb.Message)
}

// Config is a replica's configuration.
type Config struct {
	ID    uint64   // this replica, one of Peers
	Peers []uint64 // every replica of the group, this one included
	// New says the replica is joining for the first time: only then is its log
	// created, and the group bootstrapped with Peers. A replica that has run before is
	// never started as new (ErrNotNew); one whose log is lost while its rules file
	// survives gets ErrNoLog, as new or not, and must be replaced. A replica that has
	// lost both can't tell that it ran before: only the operator keeps it from being
	// started as new under its old ID.
	New bool
	// LogDir is the write-ahead log's directory. StateDir holds the replica's other
	// state: the timing rules it was created with. Neither may be inside the other.
	LogDir, StateDir string
	FS               wal.FS // the log's file system: wal.OS{}
	Rules            assign.Config
	Transport        Transport
	// Tick is Raft's clock tick: the leader sends a heartbeat each tick. ExpireEvery is
	// how often the leader proposes an Expire command.
	Tick, ExpireEvery time.Duration
	// ElectionTicks is the election timeout, in ticks (etcd Raft's ElectionTick): a
	// follower starts an election once it has counted, since a leader's last message, a
	// random number of ticks from ElectionTicks to twice it less one. The first can come
	// at once: run takes ticks and messages in one select, so a tick that fell due while
	// the replica was busy may be counted just after a message that came in meanwhile.
	// So its shortest wait is about ElectionTicks-2 ticks, and its longest 2*ElectionTicks-1
	// ticks, more if its own ticks are late. A leader that hears from no majority steps
	// down within one to two timeouts (CheckQuorum). It is needed, at least 2 (etcd
	// Raft panics on less) and at most MaxElectionTicks; DefaultElectionTicks is the one
	// to use unless there is a reason. A leader sends nothing while its log syncs, and
	// one whose sync outlasts a follower's wait loses its leadership: the shortest wait,
	// (ElectionTicks-2) times Tick, should be at least twice the slowest log write and
	// sync measured where the replicas run.
	ElectionTicks int
	Now           func() time.Time // the clock commands are dated with; nil: time.Now
	// ProposeTimeout bounds a proposal whose context has no deadline; 0: 10 s.
	ProposeTimeout time.Duration
	// SnapshotEvery is how many Raft entries the replica applies between snapshots of
	// its state machine; each snapshot is saved in the log, which is then compacted.
	// 0: 10,000. KeepEntries is how many entries before a snapshot stay in memory, for
	// a follower a little behind; one further behind is sent the snapshot. 0: 5,000.
	SnapshotEvery, KeepEntries uint64
	// NoBatch gives each proposal a Ready of its own, and so a log write and sync of
	// its own, on the replica that proposes it. By default (false) the proposals waiting
	// when the replica takes one are proposed with it and share one: up to maxBatch in
	// all, taken until their entries reach maxSizePerMsg bytes (so past it by at most the
	// last one taken, which Raft is then given in a proposal message of its own).
	// NoBatch turns off only this: the Raft messages waiting when the replica takes an
	// event are always stepped together before its Ready (see run), so a follower can put
	// several proposals' appends, and a leader several forwarded proposals, in one sync
	// either way. Numbers measured with NoBatch before that (#94) are not comparable
	// with later ones.
	NoBatch bool
	Logf    func(format string, args ...any)
	RaftLog *log.Logger // etcd Raft's own log; nil: discarded
	// OnCommitted, if set, is told how long each proposal answered with a result took,
	// from Propose's call to its result: the wait to be taken, Raft's commit (a quorum's
	// log writes and syncs) and the apply here. A proposal that ends without a result
	// (an error) is not reported. It runs in Propose's caller.
	OnCommitted func(time.Duration)
	// OnSnapshot, if set, is told of each snapshot this replica takes (not one it
	// installs): how long taking it took (encoding the state machine, saving it in the
	// log and compacting the log) and the size of its data. It runs in the replica's
	// loop, so it must not block.
	OnSnapshot func(took time.Duration, bytes int)
}

// DefaultElectionTicks is the election timeout replicas run with: 10 ticks, so a
// follower waits about 0.8 to 1.9 s at assignd's tick of 100 ms. The notes say what it is
// checked against.
const DefaultElectionTicks = 10

// MaxElectionTicks is the most ElectionTicks may be. A failover waits for a follower's
// election timeout (a leader that is gone sends nothing, and a follower campaigns only
// after about ElectionTicks to twice as many ticks), so the time it takes grows with it:
// at assignd's tick of 100 ms, 100 ticks are a wait of about 10 to 20 s before a new
// leader is even sought. The limit stops a gross misconfiguration; it does not keep the
// outline's target of a shard writable again within 2 s, which rests on the default and
// the tick (Tick has no limit of its own).
const MaxElectionTicks = 100

// ErrStopped is returned for a proposal to a replica that has stopped.
var ErrStopped = errors.New("raftnode: the replica has stopped")

// ErrOtherRules means the replica was started with other timing rules than it was
// created with: replaying its log with them could make it diverge from the others.
var ErrOtherRules = errors.New("raftnode: the timing rules differ from the ones this replica was created with")

// ErrBadEntry means a committed entry does not decode, or the state machine refused
// its position: the replica stops rather than skip it and diverge.
var ErrBadEntry = errors.New("raftnode: a committed entry can't be applied")

// ErrTooBig is returned for a command larger than an entry of the log may be.
var ErrTooBig = errors.New("raftnode: the command is larger than an entry may be")

// ErrBadConfig means Start was given a configuration it can't run with.
var ErrBadConfig = errors.New("raftnode: bad configuration")

// ErrOutcomeUnknown is returned for a proposal still waiting when the leader or the term
// changes: it may be applied later, or never. The caller retries with the same
// idempotency key, and gets the first result if there was one.
var ErrOutcomeUnknown = errors.New("raftnode: the leader changed; the proposal's outcome is unknown")

// ErrCoveredBySnapshot is returned for a proposal still waiting when its replica
// installs a snapshot from the leader. The proposal's entry may be in the snapshot,
// whose entries the replica never applies one by one, so it would not learn the
// result; or the entry may come later, or never. As with ErrOutcomeUnknown, the caller
// retries with the same idempotency key, and gets the first result if there was one.
var ErrCoveredBySnapshot = errors.New("raftnode: a snapshot was installed; the proposal's outcome is unknown")

// ErrBadSnapshot means a snapshot, from the leader or from the log, does not restore a
// state machine: it does not decode, its configuration is not the one Raft gives, it
// breaks the state's rules, or it was made with other timing rules. The replica stops,
// and a leader's snapshot never reaches the log.
var ErrBadSnapshot = errors.New("raftnode: a snapshot can't be restored")

// ErrDropped is returned when Raft refused a proposal, which happens while there is no
// leader. The command was not proposed: the caller may retry.
var ErrDropped = errors.New("raftnode: the proposal was dropped (no leader?)")

// Node is one running replica. One goroutine owns Raft and the state machine; the
// others reach it through channels.
type Node struct {
	cfg Config
	st  *Storage
	rn  *raft.RawNode
	sm  *assign.Machine
	// applied counts the commands applied, which is the state machine's index. Raft's
	// log also holds entries that are not commands (an empty one from each new leader,
	// and configuration changes), and the state machine needs consecutive indices.
	applied uint64
	cs      *pb.ConfState // the configuration, as of the last entry applied
	// appliedIdx is the Raft index of the last entry applied, and snapIdx the index of
	// the latest snapshot; installed counts the snapshots installed from a leader.
	appliedIdx, snapIdx uint64
	installed           int
	skipped             uint64 // the index of the last snapshot not taken, the state being too large

	propc     chan *proposal
	recvc     chan *pb.Message
	recvcLost atomic.Int64 // messages Step dropped, finding recvc full
	statec    chan chan Status
	stopc     chan struct{}
	donec     chan struct{}
	stop      sync.Once

	mu       sync.Mutex
	err      error // why the replica stopped by itself; nil while it runs, or after Stop
	closeErr error // from closing the log

	// Proposals of this replica carry its ID, a number drawn at each start, and a
	// sequence number, so that an entry replayed from before a restart can't answer a
	// proposal made after it.
	nonce   uint64
	seq     uint64
	waiting map[uint64]*proposal // by sequence number

	maxEntry int // the largest entry proposed: wal.MaxEntryData, lowered by tests

	lead, term uint64 // as of the last Ready: a change ends the waiting proposals

	// What a replica that loses its leader under load needs to show: ticks that came
	// late (the loop was busy, or the machine was), log writes slower than a tick, and
	// proposals Raft dropped. Each is logged at most once a second.
	lastTick                    time.Time
	lateTicks, slowSyncs, drops rateLine
	// What Stalls reports: the loop's ticks, and the messages Step was handed.
	tickAt      time.Time    // when the loop last took a tick; the loop's own
	longestTick atomic.Int64 // nanoseconds
	fromMu      sync.Mutex
	fromAt      map[uint64]heard         // by sender: the last message Step was handed from it
	longestFrom map[uint64]time.Duration // by sender
}

// rateLine logs one kind of event at most once a second, saying how many were left out
// since its last line and, for events that take time, the longest of them.
type rateLine struct {
	last   time.Time
	missed int
	worst  time.Duration
}

// note records an event that took d (0 for one that takes no time, such as a dropped
// proposal), and returns the suffix of its line, or false if the line is left out.
func (r *rateLine) note(now time.Time, d time.Duration) (string, bool) {
	r.worst = max(r.worst, d)
	if !r.last.IsZero() && now.Sub(r.last) < time.Second {
		r.missed++
		return "", false
	}
	suffix := ""
	switch {
	case r.missed > 0 && r.worst > 0:
		suffix = fmt.Sprintf("; %d more since the last such line, the longest %v", r.missed, r.worst)
	case r.missed > 0:
		suffix = fmt.Sprintf("; %d more since the last such line", r.missed)
	}
	r.last, r.missed, r.worst = now, 0, 0
	return suffix, true
}

// heard is when Step was handed a message from a sender, and the message's term.
type heard struct {
	at   time.Time
	term uint64
}

// Stalls is how long a replica went without a tick, and without a message from each
// other replica, at the longest, since it started. Raft counts its election timeout and
// heartbeats in ticks, and a leader that hears from no quorum for an election timeout
// steps down (CheckQuorum), so these are the gaps that decide whether a stall of the
// replica, of another one or of the machine ends a leadership. A tick is timed when the
// loop takes it, so a loop that is busy (a slow sync, say) or starved shows a gap; a
// message is timed when Step is handed it, before the loop's inbox, so a sender that
// stopped sending shows one, whatever stopped it (a stall, a stop, a cut link). Only two
// messages of the same term make a message gap: a sender that has nothing to send, such
// as a follower to another between two elections, is then not counted, as a new term
// begins with each election that reaches a vote. Only the replicas in Config.Peers,
// other than this one, are counted as senders. A message without a term (a forwarded
// proposal or read index: Raft sends them with term 0) is not counted, and does not
// move its sender's last message either.
type Stalls struct {
	Tick time.Duration            // the longest gap between two ticks
	From map[uint64]time.Duration // by sender: the longest gap between two of its messages of one term
}

// Stalls reports the replica's stalls so far. It never waits for the loop.
func (n *Node) Stalls() Stalls {
	n.fromMu.Lock()
	defer n.fromMu.Unlock()
	from := make(map[uint64]time.Duration, len(n.longestFrom))
	for id, d := range n.longestFrom {
		from[id] = d
	}
	return Stalls{Tick: time.Duration(n.longestTick.Load()), From: from}
}

// noteMessage records that Step was handed a message of a term from a sender. A sender
// that is not one of the other peers, and a message without a term, are not recorded.
func (n *Node) noteMessage(from, term uint64, now time.Time) {
	if term == 0 {
		return
	}
	if from == n.cfg.ID || !slices.Contains(n.cfg.Peers, from) {
		return
	}
	n.fromMu.Lock()
	defer n.fromMu.Unlock()
	if last, ok := n.fromAt[from]; ok && last.term == term {
		if gap := now.Sub(last.at); gap > n.longestFrom[from] {
			n.longestFrom[from] = gap
		}
	}
	n.fromAt[from] = heard{at: now, term: term}
}

// noteTick records that the loop took a tick.
func (n *Node) noteTick(now time.Time) {
	if !n.tickAt.IsZero() {
		if gap := now.Sub(n.tickAt); int64(gap) > n.longestTick.Load() {
			n.longestTick.Store(int64(gap))
		}
	}
	n.tickAt = now
}

type proposal struct {
	ctx    context.Context // nil: nobody waits
	cmd    assign.Command
	raw    []byte // for tests: proposed as it is, not encoded
	result chan proposalResult
	seq    uint64 // its sequence number, once prepare has encoded it
}

type proposalResult struct {
	res assign.Result
	err error
}

// Status is what a replica reports of itself.
type Status struct {
	Lead     uint64
	IsLeader bool
	Term     uint64
	Commit   uint64 // Raft's commit index
	Applied  uint64 // commands applied
	Waiting  int    // proposals of this replica waiting for their result
	Snapshot uint64 // the Raft index of the latest snapshot, taken or installed
	// Installed counts the snapshots installed from a leader since the replica started.
	Installed int
	// Refused is the index of the last snapshot not taken because the state was over the
	// limit a message can carry (0 if none).
	Refused uint64
}

// rulesFile is where StateDir keeps the timing rules.
const rulesFile = "assign-rules.json"

// maxSizePerMsg bounds the entries Raft batches in one message, beyond the first: a
// message holds at most max(one entry, maxSizePerMsg) of entries.
const maxSizePerMsg = 1 << 20

// envelopeHead is the size of the proposer's ID, nonce and sequence number.
const envelopeHead = 24

// Start opens the replica's log, checks its timing rules, and starts it.
func Start(cfg Config) (*Node, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	if cfg.RaftLog == nil {
		cfg.RaftLog = log.New(io.Discard, "", 0)
	}
	if cfg.ProposeTimeout <= 0 {
		cfg.ProposeTimeout = 10 * time.Second
	}
	if cfg.SnapshotEvery == 0 {
		cfg.SnapshotEvery = 10000
	}
	if cfg.KeepEntries == 0 {
		cfg.KeepEntries = 5000
	}
	if err := cfg.check(); err != nil {
		return nil, err
	}
	sm, err := assign.New(cfg.Rules)
	if err != nil {
		return nil, err
	}
	var nb [8]byte
	if _, err := rand.Read(nb[:]); err != nil {
		return nil, err
	}
	// A new replica first compares its rules with any recorded (other rules refuse the
	// start before a log is made), then creates its log (a log that holds state
	// refuses it, ErrNotNew), and only then records its rules. So recorded rules mean
	// the log was created, and synced, before them: a new start that finds its rules
	// recorded opens the log without creating it, and one that finds no log is a
	// replica whose log is lost. It is refused (ErrNoLog), since starting it empty
	// would let it vote as if it had never acknowledged anything. A start cut short
	// before Raft's first state reaches the log can be done again as new: the log
	// holds nothing yet. A replica that is not new opens its log first, so that one
	// whose log is lost gets ErrNoLog, whatever else it lost.
	create := cfg.New
	if cfg.New {
		missing, err := compareRules(cfg.StateDir, cfg.Rules)
		if err != nil {
			return nil, err
		}
		create = missing
	}
	st, err := openStorageAs(cfg.FS, cfg.LogDir, wal.Options{Create: create}, cfg.New)
	if cfg.New && !create && errors.Is(err, ErrNoLog) {
		return nil, fmt.Errorf("%w (its rules are recorded, so it has run before: replace it)", err)
	}
	if err != nil {
		return nil, err
	}
	if err := checkRules(cfg.StateDir, cfg.Rules, cfg.New); err != nil {
		return nil, errors.Join(err, st.Close())
	}
	// A replica restarted after a snapshot starts from it: the state machine restored,
	// and Raft told that the entries up to it are applied.
	snap, err := st.Snapshot()
	if err != nil {
		return nil, errors.Join(err, st.Close())
	}
	var cs *pb.ConfState
	md := snap.GetMetadata()
	if md.GetIndex() > 0 {
		if sm, err = restore(cfg.Rules, snap); err != nil {
			return nil, errors.Join(err, st.Close())
		}
		cs = md.GetConfState()
	}
	rn, err := raft.NewRawNode(&raft.Config{
		ID: cfg.ID, ElectionTick: cfg.ElectionTicks, HeartbeatTick: 1, Storage: st, Applied: md.GetIndex(),
		MaxSizePerMsg: maxSizePerMsg, MaxInflightMsgs: 256, CheckQuorum: true, PreVote: true,
		Logger: &raft.DefaultLogger{Logger: cfg.RaftLog},
	})
	if err != nil {
		return nil, errors.Join(err, st.Close())
	}
	if cfg.New {
		peers := make([]raft.Peer, len(cfg.Peers))
		for i, id := range cfg.Peers {
			peers[i] = raft.Peer{ID: id}
		}
		if err := rn.Bootstrap(peers); err != nil {
			return nil, errors.Join(err, st.Close())
		}
	}
	n := &Node{cfg: cfg, st: st, rn: rn, sm: sm, applied: sm.AppliedIndex(), cs: cs, appliedIdx: md.GetIndex(), snapIdx: md.GetIndex(),
		nonce: binary.BigEndian.Uint64(nb[:]),
		propc: make(chan *proposal), recvc: make(chan *pb.Message, 4096), statec: make(chan chan Status),
		stopc: make(chan struct{}), donec: make(chan struct{}), waiting: map[uint64]*proposal{}, maxEntry: wal.MaxEntryData,
		fromAt: map[uint64]heard{}, longestFrom: map[uint64]time.Duration{}}
	cfg.Logf("replica %d starts: proposals batched=%v", cfg.ID, !cfg.NoBatch)
	go n.run()
	return n, nil
}

func (cfg Config) check() error {
	if cfg.Tick <= 0 || cfg.ExpireEvery <= 0 || cfg.Transport == nil || cfg.FS == nil || cfg.ID == 0 {
		return fmt.Errorf("%w: ID, Tick, ExpireEvery, Transport and FS are needed", ErrBadConfig)
	}
	if cfg.ElectionTicks < 2 { // more than the heartbeat's one tick: etcd Raft panics on less
		return fmt.Errorf("%w: ElectionTicks is %d; it is needed, and at least 2 (DefaultElectionTicks is %d)",
			ErrBadConfig, cfg.ElectionTicks, DefaultElectionTicks)
	}
	if cfg.ElectionTicks > MaxElectionTicks {
		return fmt.Errorf("%w: ElectionTicks is %d, over the most allowed, %d: a failover waits for a follower's election timeout, about ElectionTicks to twice as many ticks, so the time it takes grows with it (DefaultElectionTicks is %d)",
			ErrBadConfig, cfg.ElectionTicks, MaxElectionTicks, DefaultElectionTicks)
	}
	seen := map[uint64]bool{}
	for _, id := range cfg.Peers {
		if id == 0 || seen[id] {
			return fmt.Errorf("%w: peers %v: an ID is 0 or given twice", ErrBadConfig, cfg.Peers)
		}
		seen[id] = true
	}
	if !seen[cfg.ID] {
		return fmt.Errorf("%w: replica %d is not one of the peers %v", ErrBadConfig, cfg.ID, cfg.Peers)
	}
	if !filepath.IsAbs(cfg.LogDir) || !filepath.IsAbs(cfg.StateDir) || within(cfg.LogDir, cfg.StateDir) || within(cfg.StateDir, cfg.LogDir) {
		return fmt.Errorf("%w: the log and state directories must be absolute paths, neither inside the other", ErrBadConfig)
	}
	return nil
}

// within reports whether dir is base or inside it.
func within(dir, base string) bool {
	rel, err := filepath.Rel(base, dir)
	return err == nil && (rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// checkRules records the timing rules in the state directory when the replica is new,
// and otherwise refuses rules other than the recorded ones.
func checkRules(dir string, rules assign.Config, isNew bool) error {
	missing, err := compareRules(dir, rules)
	switch {
	case err != nil || !missing:
		return err
	case !isNew:
		return fmt.Errorf("raftnode: %s is missing, and the replica is not new", filepath.Join(dir, rulesFile))
	}
	want, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	if err := mkdirSynced(dir); err != nil {
		return err
	}
	return writeSynced(dir, rulesFile, want)
}

// compareRules compares the recorded rules with rules, writing nothing: ErrOtherRules
// if they differ, missing if none are recorded.
func compareRules(dir string, rules assign.Config) (missing bool, err error) {
	want, err := json.Marshal(rules)
	if err != nil {
		return false, err
	}
	name := filepath.Join(dir, rulesFile)
	got, err := os.ReadFile(filepath.Clean(name))
	switch {
	case err == nil && string(got) == string(want):
		return false, nil
	case err == nil:
		return false, fmt.Errorf("%w: %s holds %s; started with %s", ErrOtherRules, name, got, want)
	case errors.Is(err, os.ErrNotExist):
		return true, nil
	}
	return false, err
}

// mkdirSynced makes dir and its missing parents, syncing the parent of each one made,
// so that a power cut does not lose the directory and the files in it.
func mkdirSynced(dir string) error {
	dir = filepath.Clean(dir)
	if _, err := os.Stat(dir); err == nil {
		return nil
	}
	parent := filepath.Dir(dir)
	if parent != dir {
		if err := mkdirSynced(parent); err != nil {
			return err
		}
	}
	if err := os.Mkdir(dir, 0o750); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return syncDir(parent)
}

func syncDir(dir string) error {
	d, err := os.Open(filepath.Clean(dir))
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// writeSynced writes a file through a temporary one, synced and renamed, then syncs
// the directory.
func writeSynced(dir, name string, data []byte) error {
	tmp := filepath.Join(dir, name+".tmp")
	f, err := os.OpenFile(filepath.Clean(tmp), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		return err
	}
	return syncDir(dir)
}

// Step hands the replica a message from another one. It does not block: a message the
// replica has no room for is dropped. Raft makes up for a lost append or heartbeat; a
// lost vote is replaced by a new election; a lost forwarded proposal is not made up
// for, and its caller's wait ends without a result.
func (n *Node) Step(m *pb.Message) {
	n.noteMessage(m.GetFrom(), m.GetTerm(), time.Now())
	select {
	case n.recvc <- m:
	default:
		n.recvcLost.Add(1)
	}
}

// Inbox reports how many received messages wait for the replica's loop, and how many
// Step has dropped so far because there was no room for them. It never waits for the
// loop: it is for telling a busy or stuck replica from an idle one.
func (n *Node) Inbox() (waiting int, dropped int64) {
	return len(n.recvc), n.recvcLost.Load()
}

// Propose proposes a command, dated now by this replica's clock, and waits until it is
// committed and applied here, or ctx ends (after ProposeTimeout, if ctx has no
// deadline). A proposal that ends with ctx, with ErrOutcomeUnknown or
// ErrCoveredBySnapshot, or with the replica stopping, may still be applied later, or
// never: the caller retries with the same idempotency key, and gets the first result
// if there was one.
func (n *Node) Propose(ctx context.Context, c assign.Command) (assign.Result, error) {
	start := time.Now()
	c.At = n.cfg.Now().UnixNano()
	res, err := n.send(ctx, &proposal{cmd: c})
	if err == nil && n.cfg.OnCommitted != nil {
		n.cfg.OnCommitted(time.Since(start))
	}
	return res, err
}

func (n *Node) send(ctx context.Context, p *proposal) (assign.Result, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, n.cfg.ProposeTimeout)
		defer cancel()
	}
	p.ctx, p.result = ctx, make(chan proposalResult, 1)
	select {
	case n.propc <- p:
	case <-n.donec:
		return assign.Result{}, n.stopped()
	case <-ctx.Done():
		return assign.Result{}, ctx.Err()
	}
	select {
	case r := <-p.result:
		return r.res, r.err
	case <-n.donec:
	case <-ctx.Done():
	}
	select {
	case r := <-p.result: // a result that came with the stop or the deadline wins
		return r.res, r.err
	default:
	}
	if ctx.Err() != nil {
		return assign.Result{}, ctx.Err()
	}
	return assign.Result{}, n.stopped()
}

// Status reports the replica's state, or false once it has stopped.
func (n *Node) Status() (Status, bool) {
	c := make(chan Status, 1)
	select {
	case n.statec <- c:
		return <-c, true
	case <-n.donec:
		return Status{}, false
	}
}

// StatusWithin is Status, giving up after d: false if the replica has stopped, or if its
// loop did not take the request within d (it is busy, or stuck). A loop that takes the
// request answers at once, into a channel with room, so only the handing over can wait.
func (n *Node) StatusWithin(d time.Duration) (Status, bool) {
	c := make(chan Status, 1)
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case n.statec <- c:
		return <-c, true
	case <-n.donec:
		return Status{}, false
	case <-t.C:
		return Status{}, false
	}
}

// Done is closed when the replica stops, by Stop or by itself.
func (n *Node) Done() <-chan struct{} { return n.donec }

// Err is why the replica stopped by itself: an error from its log (wal.ErrUnsafe among
// them, after which the process must exit through package bootmark), or ErrBadEntry.
// It is nil while the replica runs, and after Stop.
func (n *Node) Err() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.err
}

func (n *Node) stopped() error {
	if err := n.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrStopped, err)
	}
	return ErrStopped
}

// Stop stops the replica, closes its log and returns the error of closing it.
func (n *Node) Stop() error {
	n.stop.Do(func() { close(n.stopc) })
	<-n.donec
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.closeErr
}

func (n *Node) run() {
	defer close(n.donec)
	defer func() {
		err := n.st.Close()
		n.mu.Lock()
		n.closeErr = err
		n.mu.Unlock()
	}()
	tick := time.NewTicker(n.cfg.Tick)
	defer tick.Stop()
	expire := time.NewTicker(n.cfg.ExpireEvery)
	defer expire.Stop()
	for {
		select {
		case <-n.stopc:
			return
		case now := <-tick.C:
			n.noteTick(time.Now())
			// The ticker drops the ticks a busy loop misses, so a gap of more than two
			// ticks means Raft's clock fell behind: the election timeout and the
			// heartbeats are counted in ticks.
			if gap := now.Sub(n.lastTick); !n.lastTick.IsZero() && gap > 2*n.cfg.Tick {
				if suffix, ok := n.lateTicks.note(now, gap); ok {
					n.cfg.Logf("replica %d: %v between two ticks (the tick is %v)%s", n.cfg.ID, gap.Round(time.Millisecond), n.cfg.Tick, suffix)
				}
			}
			n.lastTick = now
			n.rn.Tick()
		case <-expire.C:
			n.forget()
			if n.rn.BasicStatus().RaftState == raft.StateLeader {
				n.propose(&proposal{cmd: assign.Command{Kind: assign.Expire, At: n.cfg.Now().UnixNano()}})
			}
		case m := <-n.recvc:
			_ = n.rn.Step(m) // a message Raft refuses (from an unknown peer, say) is dropped
		case p := <-n.propc:
			if n.cfg.NoBatch {
				if proposedHook != nil {
					proposedHook(false, 1)
				}
				n.propose(p)
			} else {
				n.proposeBatch(p)
			}
		case c := <-n.statec:
			s := n.rn.BasicStatus()
			c <- Status{Lead: s.Lead, IsLeader: s.RaftState == raft.StateLeader, Term: s.GetTerm(), Commit: s.GetCommit(), Applied: n.applied, Waiting: len(n.waiting),
				Snapshot: n.snapIdx, Installed: n.installed, Refused: n.skipped}
		}
		// The messages received meanwhile are stepped too, before the Ready, so that they
		// share its log write and sync. With a Ready for each message, a leader synced its
		// log for each take and for each acknowledgement that moved its commit index
		// (about 800 times a second in a probe at 500 commands a second), its loop spent
		// nearly all its time syncing, and the entries waited to commit (#90). At most the
		// inbox's size, so that one turn stays bounded (that many messages stepped, and the
		// Readys they make) and so how long a tick waits behind it; a tick can still lose
		// the select above to other ready events for more than one turn.
		n.stepWaiting(cap(n.recvc))
		for n.rn.HasReady() {
			if err := n.ready(); err != nil {
				n.mu.Lock()
				n.err = err
				n.mu.Unlock()
				n.cfg.Logf("replica %d stops: %v", n.cfg.ID, err)
				return
			}
		}
	}
}

// stepWaiting steps the messages already in the inbox, at most limit of them, without
// waiting for more.
func (n *Node) stepWaiting(limit int) {
	for range limit {
		select {
		case m := <-n.recvc:
			_ = n.rn.Step(m) // as in run: a message Raft refuses is dropped
		default:
			return
		}
	}
}

// ready handles one Ready: it checks a leader's snapshot, makes the Ready durable, then
// installs the snapshot, sends the messages and applies what it commits, and takes a
// snapshot of its own when enough entries were applied since the last.
func (n *Node) ready() error {
	rd := n.rn.Ready()
	var restored *assign.Machine
	if !raft.IsEmptySnap(rd.Snapshot) {
		// Restored before it is saved, so that a snapshot this replica can't use never
		// reaches its log.
		var err error
		// (Raft itself refuses a snapshot no newer than what the replica committed.)
		if restored, err = restore(n.cfg.Rules, rd.Snapshot); err != nil {
			return err
		}
	}
	began := time.Now()
	if err := n.st.Persist(rd); err != nil {
		return err
	}
	if took := time.Since(began); took > n.cfg.Tick {
		if suffix, ok := n.slowSyncs.note(time.Now(), took); ok {
			n.cfg.Logf("replica %d: a log write and sync took %v (the tick is %v)%s", n.cfg.ID, took.Round(time.Millisecond), n.cfg.Tick, suffix)
		}
	}
	if restored != nil {
		md := rd.Snapshot.GetMetadata()
		n.sm, n.applied, n.cs = restored, restored.AppliedIndex(), md.GetConfState()
		n.appliedIdx, n.snapIdx = md.GetIndex(), md.GetIndex()
		n.installed++
		n.cfg.Logf("replica %d installed a snapshot at index %d", n.cfg.ID, md.GetIndex())
		// The proposals still waiting may be in the snapshot, whose entries this replica
		// never applies one by one: they would wait until their callers gave up. (Raft
		// hands no committed entries with a snapshot, so none of them is answered by
		// this Ready.) This comes before the check of leader and term below, so a
		// proposal waiting through both gets this error; either says the outcome is
		// unknown.
		for seq, p := range n.waiting {
			delete(n.waiting, seq)
			p.reply(assign.Result{}, ErrCoveredBySnapshot)
		}
	}
	n.cfg.Transport.Send(rd.Messages)
	for _, e := range rd.CommittedEntries {
		if err := n.apply(e); err != nil {
			return err
		}
		n.appliedIdx = e.GetIndex()
	}
	if n.appliedIdx-max(n.snapIdx, n.skipped) >= n.cfg.SnapshotEvery {
		if err := n.snapshot(); err != nil {
			return err
		}
	}
	// A change of leader or term may have lost what this replica proposed: a forwarded
	// proposal Raft does not send again, or an entry a new leader overwrote. The ones
	// still waiting learn that their outcome is unknown, after this Ready's commands
	// have answered theirs.
	lead, term := n.lead, n.term
	if ss := rd.SoftState; ss != nil {
		lead = ss.Lead
	}
	if hs := rd.HardState; hs != nil && hs.GetTerm() > term {
		term = hs.GetTerm()
	}
	if lead != n.lead || term != n.term {
		// What the failure test reads to know who led when: every term, every replica
		// that becomes the leader, and every leader that stops being one.
		if term != n.term {
			n.cfg.Logf("replica %d is at term %d", n.cfg.ID, term)
		}
		if lead == n.cfg.ID && lead != n.lead {
			n.cfg.Logf("replica %d is the leader at term %d", n.cfg.ID, term)
		}
		if n.lead == n.cfg.ID && lead != n.cfg.ID {
			n.cfg.Logf("replica %d is no longer the leader at term %d", n.cfg.ID, term)
		}
		n.lead, n.term = lead, term
		for seq, p := range n.waiting {
			delete(n.waiting, seq)
			p.reply(assign.Result{}, ErrOutcomeUnknown)
		}
	}
	n.rn.Advance(rd)
	// A snapshot handed to the transport is reported as sent: the leader then probes
	// the follower, and a snapshot that was lost on the way is sent again, as the
	// follower can't take the entries after it.
	for _, m := range rd.Messages {
		if m.GetType() == pb.MessageType_MsgSnap {
			n.rn.ReportSnapshot(m.GetTo(), raft.SnapshotFinish)
		}
	}
	return nil
}

// snapshot takes a snapshot of the state machine at the last entry applied, saves it in
// the log and compacts the log. A state too large for a message to a follower is not
// snapshotted: the log keeps growing, which the replica reports, rather than send a
// snapshot no follower could receive.
func (n *Node) snapshot() error {
	if n.cs == nil { // not yet known on a restart before the configuration entries apply
		return nil
	}
	start := time.Now()
	data, err := encodeSnapshot(n.cs, n.sm.Snapshot())
	if err != nil {
		return err
	}
	if len(data) > maxSnapshot {
		n.cfg.Logf("replica %d: the state machine's snapshot has %d bytes, over %d: not taken", n.cfg.ID, len(data), maxSnapshot)
		n.skipped = n.appliedIdx // tried again only after SnapshotEvery more entries
		return nil
	}
	keep := uint64(0)
	if n.appliedIdx > n.cfg.KeepEntries {
		keep = n.appliedIdx - n.cfg.KeepEntries
	}
	if err := n.st.TakeSnapshot(n.appliedIdx, n.cs, data, keep); err != nil {
		return err
	}
	n.snapIdx = n.appliedIdx
	took := time.Since(start)
	// Reported before it is logged, so that a reader of the log never sees a snapshot
	// the measures do not yet count.
	if n.cfg.OnSnapshot != nil {
		n.cfg.OnSnapshot(took, len(data))
	}
	n.cfg.Logf("replica %d took a snapshot at index %d: %d bytes in %v", n.cfg.ID, n.appliedIdx, len(data), took)
	return nil
}

// maxSnapshot is the largest snapshot data a replica takes: a message to a follower
// can hold it (MaxMessage). A variable, so that a test can lower it.
var maxSnapshot = wal.MaxEntryData

// restore rebuilds a state machine from a Raft snapshot, after checking that the
// configuration its data holds is the one Raft's metadata gives.
func restore(rules assign.Config, snap *pb.Snapshot) (*assign.Machine, error) {
	md := snap.GetMetadata()
	cs, machine, err := decodeSnapshot(snap.GetData())
	if err == nil && !sameConf(cs, md.GetConfState()) {
		err = fmt.Errorf("its data holds the configuration %v, its metadata %v", cs, md.GetConfState())
	}
	var sm *assign.Machine
	if err == nil {
		sm, err = assign.Restore(rules, machine)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: at index %d: %w", ErrBadSnapshot, md.GetIndex(), err)
	}
	return sm, nil
}

// snapshotFormat is the version of a snapshot's data, which an upgraded replica must
// still read.
const snapshotFormat = 1

// snapshotData is what a replica's Raft snapshot holds: the group's configuration and
// the state machine's own snapshot (versioned on its own). The configuration is kept
// in the data, and not only in Raft's metadata, so that the data alone is the
// replica's whole state.
type snapshotData struct {
	Format         int             `json:"format"`
	Voters         []uint64        `json:"voters"`
	Learners       []uint64        `json:"learners,omitempty"`
	VotersOutgoing []uint64        `json:"voters_outgoing,omitempty"`
	LearnersNext   []uint64        `json:"learners_next,omitempty"`
	AutoLeave      bool            `json:"auto_leave,omitempty"`
	Machine        json.RawMessage `json:"machine"`
}

func encodeSnapshot(cs *pb.ConfState, machine []byte) ([]byte, error) {
	b, err := json.Marshal(snapshotData{Format: snapshotFormat, Voters: cs.GetVoters(), Learners: cs.GetLearners(),
		VotersOutgoing: cs.GetVotersOutgoing(), LearnersNext: cs.GetLearnersNext(), AutoLeave: cs.GetAutoLeave(), Machine: machine})
	if err != nil {
		return nil, fmt.Errorf("raftnode: encoding a snapshot: %w", err)
	}
	return b, nil
}

func decodeSnapshot(b []byte) (*pb.ConfState, []byte, error) {
	var d snapshotData
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return nil, nil, fmt.Errorf("decoding: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, nil, errors.New("decoding: more data after the snapshot")
	}
	if d.Format < 1 || d.Format > snapshotFormat {
		return nil, nil, fmt.Errorf("format %d, this replica reads 1 to %d", d.Format, snapshotFormat)
	}
	cs := &pb.ConfState{Voters: d.Voters, Learners: d.Learners, VotersOutgoing: d.VotersOutgoing, LearnersNext: d.LearnersNext}
	if d.AutoLeave {
		cs.AutoLeave = proto.Bool(true)
	}
	return cs, d.Machine, nil
}

// sameConf reports whether two configurations have the same members in each role.
func sameConf(a, b *pb.ConfState) bool {
	same := func(x, y []uint64) bool {
		x, y = slices.Clone(x), slices.Clone(y)
		slices.Sort(x)
		slices.Sort(y)
		return slices.Equal(x, y)
	}
	return same(a.GetVoters(), b.GetVoters()) && same(a.GetLearners(), b.GetLearners()) &&
		same(a.GetVotersOutgoing(), b.GetVotersOutgoing()) && same(a.GetLearnersNext(), b.GetLearnersNext()) &&
		a.GetAutoLeave() == b.GetAutoLeave()
}

// forget drops the proposals whose callers have stopped waiting.
func (n *Node) forget() {
	for seq, p := range n.waiting {
		if p.ctx.Err() != nil {
			delete(n.waiting, seq)
		}
	}
}

// maxBatch is the most proposals proposeBatch takes for one Ready.
const maxBatch = 256

// proposedHook, when set (by tests, before any replica starts), is told of each take
// from the proposals waiting: batched, and how many were taken, or alone (one).
var proposedHook func(batched bool, taken int)

// proposeBatch takes first, then every proposal already waiting to be taken, up to
// maxBatch in all and while their entries total under maxSizePerMsg bytes, without
// waiting for more, and proposes them together (see step): they then go into one Ready,
// and share its log write and sync.
//
// The proposal message that carries them holds entries of at most maxSizePerMsg bytes in
// all, or a single entry: an entry that would take it past that bound is proposed in a
// message of its own, after the others and before the same Ready. So a proposal message,
// which a follower forwards to its leader whole (Raft never splits one), is never larger
// than an append message Raft itself makes, and the transport carries it (MaxMessage).
func (n *Node) proposeBatch(first *proposal) {
	var ps []*proposal
	var ents []*pb.Entry
	size, msgSize := 0, 0 // the take's entries, and those of the message being made
	add := func(p *proposal) {
		data := n.prepare(p)
		if data == nil {
			return
		}
		if len(ents) > 0 && msgSize+len(data) > maxSizePerMsg {
			n.step(ps, ents)
			ps, ents, msgSize = nil, nil, 0
		}
		ps, ents = append(ps, p), append(ents, &pb.Entry{Data: data})
		size, msgSize = size+len(data), msgSize+len(data)
	}
	add(first)
	taken := 1
take:
	for ; taken < maxBatch && size < maxSizePerMsg; taken++ {
		select {
		case p := <-n.propc:
			add(p)
		default:
			break take
		}
	}
	if proposedHook != nil {
		proposedHook(true, taken)
	}
	n.step(ps, ents)
}

// propose hands one proposal to Raft on its own.
func (n *Node) propose(p *proposal) {
	if data := n.prepare(p); data != nil {
		n.step([]*proposal{p}, []*pb.Entry{{Data: data}})
	}
}

// prepare returns p's entry, numbered with the next sequence number unless it is a
// test's raw entry; if p is refused it is answered at once, and prepare returns nil.
func (n *Node) prepare(p *proposal) []byte {
	data := p.raw
	if data == nil {
		b, err := assign.EncodeCommand(p.cmd)
		if err != nil {
			p.reply(assign.Result{}, err)
			return nil
		}
		n.seq++
		p.seq = n.seq
		data = envelope(n.cfg.ID, n.nonce, n.seq, b)
	}
	if len(data) > n.maxEntry {
		p.reply(assign.Result{}, fmt.Errorf("%w: %d bytes; the limit is %d", ErrTooBig, len(data), n.maxEntry))
		return nil
	}
	return data
}

// step hands the entries of ps to Raft in one proposal message. A leader appends them
// together and sends them to each follower in one append message (or more, of up to
// maxSizePerMsg bytes each), where a proposal message for each entry would make it
// send one append message for each, and use up the 256 that Raft lets be in flight to
// a follower. Raft takes the entries all together, or drops them all.
func (n *Node) step(ps []*proposal, ents []*pb.Entry) {
	if len(ps) == 0 {
		return
	}
	err := n.rn.Step(&pb.Message{Type: pb.MsgProp.Enum(), From: proto.Uint64(n.cfg.ID), Entries: ents})
	if err != nil {
		// Raft drops a proposal message's entries all together, so each proposal of the
		// message counts as one dropped proposal in the line, which is logged at most
		// once a second (the ones left out are counted in the next line).
		now := time.Now()
		for range ps {
			if suffix, ok := n.drops.note(now, 0); ok {
				s := n.rn.BasicStatus()
				// GetTerm: the hard state's fields are pointers (proto2), and s.Term would
				// print an address.
				n.cfg.Logf("replica %d dropped a proposal: %v (as %v, leader %d, term %d)%s", n.cfg.ID, err, s.RaftState, s.Lead, s.GetTerm(), suffix)
			}
		}
	}
	for _, p := range ps {
		switch {
		case err != nil:
			p.reply(assign.Result{}, fmt.Errorf("%w: %w", ErrDropped, err))
		case p.raw != nil:
			p.reply(assign.Result{}, nil) // a test's raw entry: proposed, and nothing to wait for
		case p.result != nil:
			n.waiting[p.seq] = p
		}
	}
}

// envelope is a proposal's entry: the proposer's ID, nonce and sequence number, then
// the encoded command.
func envelope(id, nonce, seq uint64, cmd []byte) []byte {
	b := make([]byte, envelopeHead, envelopeHead+len(cmd))
	binary.BigEndian.PutUint64(b, id)
	binary.BigEndian.PutUint64(b[8:], nonce)
	binary.BigEndian.PutUint64(b[16:], seq)
	return append(b, cmd...)
}

func (p *proposal) reply(res assign.Result, err error) {
	if p.result != nil {
		p.result <- proposalResult{res, err}
	}
}

// apply applies one committed entry. Every replica, the proposer included, applies the
// command decoded from the entry, never the one it holds in memory.
func (n *Node) apply(e *pb.Entry) error {
	switch e.GetType() {
	case pb.EntryType_EntryConfChange:
		var cc pb.ConfChange
		if err := proto.Unmarshal(e.GetData(), &cc); err != nil {
			return fmt.Errorf("%w: entry %d, a configuration change: %w", ErrBadEntry, e.GetIndex(), err)
		}
		n.cs = n.rn.ApplyConfChange(&cc)
		return nil
	case pb.EntryType_EntryNormal:
	default:
		return fmt.Errorf("%w: entry %d has type %v", ErrBadEntry, e.GetIndex(), e.GetType())
	}
	d := e.GetData()
	if len(d) == 0 { // a new leader's empty entry
		return nil
	}
	if len(d) < envelopeHead {
		return fmt.Errorf("%w: entry %d has %d bytes", ErrBadEntry, e.GetIndex(), len(d))
	}
	c, err := assign.DecodeCommand(d[envelopeHead:])
	if err != nil {
		return fmt.Errorf("%w: entry %d: %w", ErrBadEntry, e.GetIndex(), err)
	}
	res, err := n.sm.Apply(n.applied+1, c)
	if err != nil {
		return fmt.Errorf("%w: entry %d: %w", ErrBadEntry, e.GetIndex(), err)
	}
	n.applied++
	if binary.BigEndian.Uint64(d) == n.cfg.ID && binary.BigEndian.Uint64(d[8:]) == n.nonce {
		seq := binary.BigEndian.Uint64(d[16:])
		if p, ok := n.waiting[seq]; ok {
			delete(n.waiting, seq)
			p.reply(res, nil)
		}
	}
	return nil
}
