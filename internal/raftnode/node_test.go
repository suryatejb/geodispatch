package raftnode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"

	"github.com/suryatejb/geodispatch/internal/assign"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

type (
	pbEntry   = pb.Entry
	pbMessage = pb.Message
)

func normalEntry(data []byte) *pb.Entry {
	return &pb.Entry{Index: proto.Uint64(1), Term: proto.Uint64(1), Type: pb.EntryType_EntryNormal.Enum(), Data: data}
}

func newMessage(from, to uint64) *pb.Message {
	return &pb.Message{From: proto.Uint64(from), To: proto.Uint64(to), Type: pb.MessageType_MsgHeartbeat.Enum()}
}

// transportFunc is a Transport made of a function.
type transportFunc func([]*pb.Message)

func (f transportFunc) Send(m []*pb.Message) { f(m) }

// The node tests run three replicas in one process, on real logs in temporary
// directories, over a MemNet behind a Faults.
//
// Their timing is set so that the worst stall seen on the CI runner can't end a
// leadership (#42). A replica's loop that stalls takes no tick and sends nothing: a
// leader that hears from no quorum for an election timeout of its ticks steps down
// (CheckQuorum), and a follower that hears nothing from the leader for its own timeout
// campaigns, the shortest of which is about ElectionTicks-2 ticks (Config.ElectionTicks).
// The rule: that shortest wait, at the test tick, is at least twice worstStall, the
// longest gap between two ticks recorded on CI that is not shown to be at a replica's
// snapshot install (900 ms, #21's CI run 51401152202; the notes give each source, and why
// the gaps shown to be at an install, up to 2.36 s, are left out). The twice is the
// margin #40's rule against slow syncs has, as a stall longer than any recorded yet may
// come. cmd/assignd's test replicas keep the same value (its worstStall).
const worstStall = 900 * time.Millisecond

// testTick is the tick of every test replica but those of the tests about elections:
// at testElectionTicks, a follower waits at least about 48 ticks, 1.92 s, over twice
// worstStall (TestTheTestTimingWithstandsTheWorstStall).
const testTick = 40 * time.Millisecond

// testElectionTicks is the election timeout of every test replica but those of the
// tests about elections (productionTimeout): 50 ticks, so a follower waits about 1.92 to
// 3.96 s at the test tick. The rule against slow syncs (Config.ElectionTicks) is met too:
// twice the slowest log write and sync seen on the CI runner, 203 ms, is 406 ms. The
// production timeout's 10 ticks, at this tick, are a wait of about 320 to 760 ms:
// TestSlowSyncsStartNoElection shows that 50 ticks keep the leadership under 900 ms
// syncs, and its planted fault short-timeout-slow-syncs that 10 ticks lose it.
const testElectionTicks = 50

// electionTestTick is the tick of the tests about elections, which keep the production
// election timeout, DefaultElectionTicks (productionTimeout): at 10 ticks a follower
// waits at least about 8 ticks, 2 s, over twice worstStall. At the tick they had
// before, 10 ms, that wait was 80 ms, and a stall of a follower of 260 ms (seen on CI,
// #42) ended a leadership: TestAStalledFollowerKeepsTheLeader, and its planted fault
// old-election-timing.
const electionTestTick = 250 * time.Millisecond

// productionTimeout gives a cluster's replicas the production election timeout,
// DefaultElectionTicks, for the tests about elections: what they check is when an
// election timeout fires (a leader's step-down, a pre-vote), and they keep the timeout
// replicas run with, in ticks. Their tick is electionTestTick, so that the worst stall
// seen on CI can't end a leadership.
func productionTimeout(c *cluster) { c.electionTicks, c.tick = DefaultElectionTicks, electionTestTick }

type cluster struct {
	t      *testing.T
	ids    []uint64
	net    *MemNet
	faults *Faults
	rules  assign.Config
	expire time.Duration
	// electionTicks and tick are the replicas' ElectionTicks and Tick: testElectionTicks
	// and testTick, or the production timeout at electionTestTick (productionTimeout).
	electionTicks int
	tick          time.Duration
	nodes         map[uint64]*Node
	dirs          map[uint64]string
	fs            map[uint64]wal.FS

	proposeTimeout time.Duration // for replicas started from now on; 0: the default
	// snapshotEvery and keepEntries are the replicas' SnapshotEvery and KeepEntries;
	// 0: the defaults. wrap, if set, wraps each replica's transport.
	snapshotEvery, keepEntries uint64
	wrap                       func(Transport) Transport
	// noBatch is the replicas' NoBatch: set for every test when GEODISPATCH_TEST_BATCH
	// is "off", so that the package's tests run in both modes.
	noBatch bool
	checked bool                             // checkMode has been called for the cluster's test
	logf    func(format string, args ...any) // the replicas' Logf; nil: t.Logf

	started []*Node // every replica the cluster started, restarts too: reportStalls reads them
	// reportf, if set, takes reportStalls's line in place of the test's log (for the test of
	// the report itself).
	reportf func(format string, args ...any)
}

// logfOrT is the replicas' Logf: c.logf, or the test's log.
func (c *cluster) logfOrT() func(format string, args ...any) {
	if c.logf != nil {
		return c.logf
	}
	return c.t.Logf
}

// reportStalls logs, as a report line (which CI's testgate prints whether the test passes
// or not), the longest gap between two ticks of any replica the cluster started and the
// longest between two messages of one term from one replica to another, with the
// timing they are to be read against. A message gap also counts the time a test stopped
// a replica or cut its links on purpose, within one term.
func (c *cluster) reportStalls() {
	var tick, msg time.Duration
	var tickAt, msgFrom, msgTo uint64
	for _, n := range c.started {
		s := n.Stalls()
		if s.Tick > tick {
			tick, tickAt = s.Tick, n.cfg.ID
		}
		for from, d := range s.From {
			if d > msg {
				msg, msgFrom, msgTo = d, from, n.cfg.ID
			}
		}
	}
	if len(c.started) == 0 {
		return
	}
	m := "no message"
	if msgTo != 0 {
		m = fmt.Sprintf("%v (from replica %d to %d)", msg.Round(time.Millisecond), msgFrom, msgTo)
	}
	tg := "no tick gap"
	if tickAt != 0 {
		tg = fmt.Sprintf("%v (replica %d)", tick.Round(time.Millisecond), tickAt)
	}
	cfg := c.started[0].cfg
	logf := c.t.Logf
	if c.reportf != nil {
		logf = c.reportf
	}
	logf("report: stalls: the longest gap between two ticks %s, between two messages %s; the tick is %v, ElectionTicks %d",
		tg, m, cfg.Tick, cfg.ElectionTicks)
}

// newCluster starts three new replicas. expire is how often the leader proposes an
// Expire command; tests that compare the machines at the end set it long, so that the
// replicas stop at the same command.
func newCluster(t *testing.T, seed uint64, rules assign.Config, expire time.Duration, opts ...func(*cluster)) *cluster {
	t.Helper()
	return newClusterOn(t, seed, rules, expire, func(uint64) wal.FS { return wal.OS{} }, opts...)
}

// newClusterOn is newCluster with each replica's log on the file system fs gives.
func newClusterOn(t *testing.T, seed uint64, rules assign.Config, expire time.Duration, fs func(id uint64) wal.FS, opts ...func(*cluster)) *cluster {
	t.Helper()
	net := NewMemNet()
	c := &cluster{t: t, ids: []uint64{1, 2, 3}, net: net, faults: NewFaults(net, seed), rules: rules, expire: expire,
		electionTicks: testElectionTicks, tick: testTick, nodes: map[uint64]*Node{}, dirs: map[uint64]string{}, fs: map[uint64]wal.FS{}, noBatch: batchOff()}
	for _, id := range c.ids {
		c.dirs[id] = t.TempDir()
		c.fs[id] = fs(id)
	}
	for _, o := range opts {
		o(c)
	}
	if !c.checked {
		// Registered before the replicas' Stop, so that it runs after it (cleanups run
		// last first).
		c.checked = true
		checkMode(t)
	}
	t.Cleanup(func() {
		for _, id := range c.ids {
			if n := c.nodes[id]; n != nil {
				_ = n.Stop()
			}
		}
		c.faults.Wait()
		c.reportStalls()
	})
	for _, id := range c.ids {
		if err := c.start(id, true); err != nil {
			t.Fatalf("replica %d: Start: %v", id, err)
		}
	}
	return c
}

func (c *cluster) config(id uint64, isNew bool) Config {
	var tr Transport = c.faults
	if c.wrap != nil {
		tr = c.wrap(tr)
	}
	return Config{ID: id, Peers: c.ids, New: isNew, LogDir: filepath.Join(c.dirs[id], "wal"),
		StateDir: filepath.Join(c.dirs[id], "state"), FS: c.fs[id], Rules: c.rules, Transport: tr,
		Tick: c.tick, ElectionTicks: c.electionTicks, ExpireEvery: c.expire, ProposeTimeout: c.proposeTimeout, Logf: c.logfOrT(),
		SnapshotEvery: c.snapshotEvery, KeepEntries: c.keepEntries, NoBatch: c.noBatch}
}

// batchOff reports whether the tests run with batching off (GEODISPATCH_TEST_BATCH=off).
// Any other value but empty fails the test run, so that a misspelt mode can't pass for
// the default.
func batchOff() bool {
	switch v := os.Getenv("GEODISPATCH_TEST_BATCH"); v {
	case "":
		return false
	case "off":
		return true
	default:
		panic("GEODISPATCH_TEST_BATCH must be empty or off, not " + v)
	}
}

func (c *cluster) start(id uint64, isNew bool) error {
	if !c.checked {
		// checkMode must be registered before the replicas' Stop (see newClusterOn): here
		// it would run before Stop, and miss the takes of the last moments.
		c.t.Fatal("the cluster's mode was not checked before its replicas were started")
	}
	n, err := Start(c.config(id, isNew))
	if err != nil {
		return err
	}
	c.nodes[id] = n
	c.started = append(c.started, n)
	c.net.Join(id, n)
	return nil
}

// stop stops a replica, as a crash would as far as its log is concerned: every Ready
// it handled was synced before its messages went out.
func (c *cluster) stop(id uint64) {
	c.t.Helper()
	c.net.Leave(id)
	if err := c.nodes[id].Stop(); err != nil {
		c.t.Fatalf("replica %d: Stop: %v", id, err)
	}
	c.nodes[id] = nil
}

func (c *cluster) running() []uint64 {
	var out []uint64
	for _, id := range c.ids {
		if c.nodes[id] != nil {
			out = append(out, id)
		}
	}
	return out
}

// leader waits until one of the given replicas leads and every one of them, the leader
// too, names it the leader. It reads every status first and compares them after, so a
// replica read before the leader is held to the same leader as one read after it.
func (c *cluster) leader(among ...uint64) uint64 {
	c.t.Helper()
	if len(among) == 0 {
		among = c.running()
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var lead uint64
		named := make([]uint64, 0, len(among))
		for _, id := range among {
			s, ok := c.nodes[id].Status()
			if !ok {
				c.t.Fatalf("replica %d stopped: %v", id, c.nodes[id].Err())
			}
			if s.IsLeader {
				lead = id
			}
			named = append(named, s.Lead)
		}
		agree := lead != 0
		for _, l := range named {
			if l != lead {
				agree = false
			}
		}
		if agree {
			return lead
		}
		time.Sleep(testTick)
	}
	c.t.Fatalf("no leader among %v within 10 s", among)
	return 0
}

// propose proposes through a replica, again while Raft drops the proposal for want of
// a leader (which leaves nothing proposed), and fails the test on any other error.
func (c *cluster) propose(id uint64, cmd assign.Command) assign.Result {
	c.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		res, err := c.nodes[id].Propose(ctx, cmd)
		cancel()
		switch {
		case err == nil:
			c.checkResult(cmd, res)
			return res
		case errors.Is(err, ErrDropped) && time.Now().Before(deadline):
			time.Sleep(testTick)
		default:
			c.t.Fatalf("replica %d: Propose(%+v): %v", id, cmd, err)
		}
	}
}

// proposeRetrying proposes through the leader, and again with the same command when a
// proposal's outcome is unknown: lost with the messages carrying it, or still in
// flight when its time ran out. A retried update may find its first try applied. It
// returns the number of tries.
func (c *cluster) proposeRetrying(cmd assign.Command) (tries int) {
	c.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		tries++
		ctx, cancel := context.WithTimeout(context.Background(), 50*testTick)
		res, err := c.nodes[c.leader()].Propose(ctx, cmd)
		cancel()
		switch {
		case err == nil && (res.Code == assign.OK || tries > 1 && res.Code == assign.StaleSeq):
			c.checkResult(cmd, res)
			return tries
		case err == nil:
			c.t.Fatalf("Propose(%+v), try %d: %+v", cmd, tries, res)
		case !errors.Is(err, ErrDropped) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, ErrOutcomeUnknown):
			c.t.Fatalf("Propose(%+v): %v", cmd, err)
		}
	}
	c.t.Fatalf("Propose(%+v): no result within 60 s", cmd)
	return tries
}

// checkResult fails the test if an update's result is not about the vehicle updated:
// the result of another command handed to the wrong caller.
func (c *cluster) checkResult(cmd assign.Command, res assign.Result) {
	c.t.Helper()
	if cmd.Kind == assign.UpdateVehicle && res.Code == assign.OK && (res.Vehicle == nil || res.Vehicle.ID != cmd.VehicleID) {
		c.t.Fatalf("the result of updating %s is about another vehicle: %+v", cmd.VehicleID, res)
	}
}

// settle waits until the running replicas have applied the same commands, at least
// least of them, and Raft has nothing more to commit.
func (c *cluster) settle(least uint64) {
	c.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var first Status
		same := true
		for i, id := range c.running() {
			s, ok := c.nodes[id].Status()
			if !ok {
				c.t.Fatalf("replica %d stopped: %v", id, c.nodes[id].Err())
			}
			if i == 0 {
				first = s
			} else if s.Applied != first.Applied || s.Commit != first.Commit {
				same = false
			}
		}
		if same && first.Applied >= least {
			return
		}
		time.Sleep(5 * testTick)
	}
	c.t.Fatalf("the replicas did not settle on %d commands or more within 15 s", least)
}

// stopAndCompare stops every replica and checks that their state machines are the
// same, and pass their own invariant check.
func (c *cluster) stopAndCompare() []*assign.Machine {
	c.t.Helper()
	nodes := map[uint64]*Node{}
	for _, id := range c.running() {
		nodes[id] = c.nodes[id]
		c.stop(id)
	}
	var want []byte
	var out []*assign.Machine
	for id, n := range nodes {
		if err := n.sm.Check(); err != nil {
			c.t.Fatalf("replica %d: the state machine's check: %v", id, err)
		}
		b := n.sm.Snapshot()
		if want == nil {
			want = b
		} else if !bytes.Equal(b, want) {
			c.t.Fatalf("replica %d's state machine differs from another's", id)
		}
		out = append(out, n.sm)
	}
	return out
}

// update is a vehicle's first location update.
func update(vehicle string) assign.Command {
	return assign.Command{Kind: assign.UpdateVehicle, VehicleID: vehicle, Seq: 1, Status: assign.Available}
}

var never = time.Hour // an Expire cadence that does not come up in a test

// Commands proposed through any replica, followers included, are applied in the same
// order everywhere.
func TestReplicasAgree(t *testing.T) {
	c := newCluster(t, 1, assign.DefaultConfig, never)
	c.leader()
	for i := range 40 {
		if res := c.propose(c.ids[i%3], update(fmt.Sprint("v", i))); res.Code != assign.OK {
			t.Fatalf("update %d: %+v", i, res)
		}
	}
	c.settle(40)
	for _, m := range c.stopAndCompare() {
		if m.AppliedIndex() != 40 {
			t.Fatalf("%d commands applied, want 40", m.AppliedIndex())
		}
	}
}

// With messages lost and delayed, the replicas still agree.
func TestReplicasAgreeOverABadNetwork(t *testing.T) {
	c := newCluster(t, 2, assign.DefaultConfig, never)
	c.faults.Drop(0.2)
	c.faults.Delay(0, 3*testTick)
	retried := 0
	for i := range 30 {
		if tries := c.proposeRetrying(update(fmt.Sprint("v", i))); tries > 1 {
			retried++
		}
	}
	c.faults.Heal()
	c.settle(30)
	t.Logf("%d of 30 updates needed another try", retried)
	for _, m := range c.stopAndCompare() {
		for i := range 30 {
			if _, ok := m.Vehicle(fmt.Sprint("v", i)); !ok {
				t.Fatalf("vehicle v%d is missing", i)
			}
		}
	}
}

// A command whose result was returned survives the loss of the leader, and the old
// leader, restarted from its log, catches up.
func TestAcknowledgedResultsSurviveLeaderLoss(t *testing.T) {
	c := newCluster(t, 3, assign.DefaultConfig, never)
	old := c.leader()
	for i := range 10 {
		if res := c.propose(old, update(fmt.Sprint("before", i))); res.Code != assign.OK {
			t.Fatalf("update %d: %+v", i, res)
		}
	}
	c.stop(old)
	lead := c.leader()
	for i := range 10 {
		if res := c.propose(lead, update(fmt.Sprint("after", i))); res.Code != assign.OK {
			t.Fatalf("update %d after the leader's loss: %+v", i, res)
		}
	}
	if err := c.start(old, false); err != nil {
		t.Fatalf("restarting the old leader: %v", err)
	}
	c.settle(20)
	for _, m := range c.stopAndCompare() {
		for i := range 10 {
			for _, v := range []string{fmt.Sprint("before", i), fmt.Sprint("after", i)} {
				if _, ok := m.Vehicle(v); !ok {
					t.Fatalf("vehicle %s, acknowledged, is missing", v)
				}
			}
		}
	}
}

// A replica stopped while the others commit catches up from the leader when it
// restarts from its log.
func TestRestartedReplicaCatchesUp(t *testing.T) {
	c := newCluster(t, 4, assign.DefaultConfig, never)
	lead := c.leader()
	follower := c.ids[0]
	if follower == lead {
		follower = c.ids[1]
	}
	c.propose(lead, update("first"))
	c.settle(1)
	c.stop(follower)
	for i := range 15 {
		c.propose(lead, update(fmt.Sprint("v", i)))
	}
	if err := c.start(follower, false); err != nil {
		t.Fatalf("restarting replica %d: %v", follower, err)
	}
	c.settle(16)
	c.stopAndCompare()
}

// A leader cut off from the others can't commit: its proposal times out, the majority
// elects another leader and goes on, and once the network heals, the cut-off
// proposal is not applied anywhere.
func TestMinorityCannotCommit(t *testing.T) {
	c := newCluster(t, 5, assign.DefaultConfig, never)
	old := c.leader()
	c.propose(old, update("first"))
	c.settle(1)
	c.faults.Isolate(old, c.ids)
	ctx, cancel := context.WithTimeout(context.Background(), 30*testTick)
	_, err := c.nodes[old].Propose(ctx, update("cut-off"))
	cancel()
	if err == nil {
		t.Fatal("the cut-off leader's proposal was acknowledged")
	}
	var rest []uint64
	for _, id := range c.ids {
		if id != old {
			rest = append(rest, id)
		}
	}
	lead := c.leader(rest...)
	if res := c.propose(lead, update("majority")); res.Code != assign.OK {
		t.Fatalf("the majority's update: %+v", res)
	}
	c.faults.Heal()
	c.leader()
	c.settle(2)
	for _, m := range c.stopAndCompare() {
		if _, ok := m.Vehicle("cut-off"); ok {
			t.Fatal("the cut-off leader's command was applied")
		}
		if _, ok := m.Vehicle("majority"); !ok {
			t.Fatal("the majority's command is missing")
		}
	}
}

// A committed entry that does not decode stops every replica, which would otherwise
// skip it, or apply something else in its place.
func TestBadEntryStopsTheReplicas(t *testing.T) {
	for name, raw := range map[string][]byte{
		"shorter than the envelope": []byte("short"),
		"not a command":             append(make([]byte, envelopeHead), "not a command"...),
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, 6, assign.DefaultConfig, never)
			lead := c.leader()
			c.propose(lead, update("first"))
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := c.nodes[lead].send(ctx, &proposal{raw: raw}); err != nil {
				t.Fatalf("proposing the bad entry: %v", err)
			}
			for _, id := range c.ids {
				select {
				case <-c.nodes[id].Done():
				case <-time.After(10 * time.Second):
					t.Fatalf("replica %d did not stop", id)
				}
				if err := c.nodes[id].Err(); !errors.Is(err, ErrBadEntry) {
					t.Fatalf("replica %d stopped with %v, want ErrBadEntry", id, err)
				}
				if c.nodes[id].applied != 1 {
					t.Fatalf("replica %d applied %d commands, want 1", id, c.nodes[id].applied)
				}
			}
		})
	}
}

// A replica whose log fails to sync stops, and answers proposals with ErrStopped; the
// others go on.
func TestFailedSyncStopsTheReplica(t *testing.T) {
	failing := map[uint64]*atomic.Bool{1: {}, 2: {}, 3: {}}
	net := NewMemNet()
	c := &cluster{t: t, ids: []uint64{1, 2, 3}, net: net, faults: NewFaults(net, 7), rules: assign.DefaultConfig,
		expire: never, electionTicks: testElectionTicks, tick: testTick, nodes: map[uint64]*Node{}, dirs: map[uint64]string{}, fs: map[uint64]wal.FS{}, noBatch: batchOff()}
	for _, id := range c.ids {
		c.dirs[id] = t.TempDir()
		c.fs[id] = syncFailFS{failing: failing[id]}
	}
	c.checked = true
	checkMode(t) // before the replicas' Stop, so that it runs after it
	t.Cleanup(func() {
		for _, id := range c.ids {
			if n := c.nodes[id]; n != nil {
				_ = n.Stop()
			}
		}
		c.faults.Wait()
		c.reportStalls()
	})
	for _, id := range c.ids {
		if err := c.start(id, true); err != nil {
			t.Fatal(err)
		}
	}
	lead := c.leader()
	c.propose(lead, update("first"))
	c.settle(1)
	bad := c.ids[0] // a follower: the leader and the other follower are a majority
	if bad == lead {
		bad = c.ids[1]
	}
	failing[bad].Store(true)
	c.propose(lead, update("second"))
	select {
	case <-c.nodes[bad].Done():
	case <-time.After(10 * time.Second):
		t.Fatalf("replica %d did not stop", bad)
	}
	if err := c.nodes[bad].Err(); !errors.Is(err, errSyncFailed) {
		t.Fatalf("replica %d stopped with %v, want the failed sync", bad, err)
	}
	if _, err := c.nodes[bad].Propose(context.Background(), update("third")); !errors.Is(err, ErrStopped) {
		t.Fatalf("a proposal to the stopped replica: %v, want ErrStopped", err)
	}
	c.net.Leave(bad)
	c.nodes[bad] = nil
	c.propose(lead, update("third"))
	c.settle(3)
}

// The timing rules a replica was created with are the only ones it starts with, and a
// replica that is not new needs its log.
func TestStartRefusals(t *testing.T) {
	t.Chdir(t.TempDir()) // the relative directories below must not reach the source tree
	dir := t.TempDir()
	cfg := Config{ID: 1, Peers: []uint64{1}, New: true, LogDir: filepath.Join(dir, "wal"), StateDir: filepath.Join(dir, "state"),
		FS: wal.OS{}, Rules: assign.DefaultConfig, Transport: NewMemNet(), Tick: testTick, ElectionTicks: testElectionTicks, ExpireEvery: never, NoBatch: batchOff()}
	checkMode(t)
	n, err := Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { s, _ := n.Status(); return s.IsLeader })
	if _, err := Start(cfg); err == nil || strings.Contains(err.Error(), "replace it") {
		t.Fatalf("a second start while the replica runs: %v, want a refusal that does not say to replace it", err)
	}
	copyCfg := cfg
	copyCfg.New = false
	if _, err := Start(copyCfg); !errors.Is(err, wal.ErrInUse) {
		t.Fatalf("a second copy, not new, while the replica runs: %v, want the log's lock (wal.ErrInUse)", err)
	}
	if err := n.Stop(); err != nil {
		t.Fatal(err)
	}
	cfg.New = false
	other := cfg
	other.Rules.Lease *= 2
	if _, err := Start(other); !errors.Is(err, ErrOtherRules) {
		t.Fatalf("other rules: %v, want ErrOtherRules", err)
	}
	again := cfg
	again.New = true
	before := dirFiles(t, cfg.LogDir)
	if _, err := Start(again); !errors.Is(err, ErrNotNew) {
		t.Fatalf("started as new again: %v, want ErrNotNew", err)
	}
	if after := dirFiles(t, cfg.LogDir); !maps.Equal(after, before) {
		t.Fatalf("the refused new start changed the log's files: %v, then %v", before, after)
	}
	lost := cfg
	lost.LogDir = filepath.Join(dir, "elsewhere")
	if _, err := Start(lost); !errors.Is(err, ErrNoLog) {
		t.Fatalf("no log: %v, want ErrNoLog", err)
	}
	lost.New = true // its rules are recorded: it has run before
	if _, err := Start(lost); !errors.Is(err, ErrNoLog) || !strings.Contains(err.Error(), "replace it") {
		t.Fatalf("no log, started as new with its rules recorded: %v, want ErrNoLog, and the advice to replace it", err)
	}
	if _, err := os.Stat(lost.LogDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused new start made a log: %v", err)
	}
	// A replaced volume: the log's directory is there, and empty.
	if err := os.Mkdir(lost.LogDir, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, isNew := range []bool{false, true} {
		lost.New = isNew
		_, err := Start(lost)
		if !errors.Is(err, ErrNoLog) || isNew != strings.Contains(err.Error(), "replace it") {
			t.Fatalf("an empty log directory, new %v, its rules recorded: %v, want ErrNoLog, with the advice to replace it if new", isNew, err)
		}
		if names := dirFiles(t, lost.LogDir); len(names) != 0 {
			t.Fatalf("the refused start wrote %v into the empty log directory", names)
		}
	}
	rules := filepath.Join(cfg.StateDir, rulesFile)
	saved, err := os.ReadFile(rules)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(rules); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(cfg); err == nil || !strings.Contains(err.Error(), "is missing") {
		t.Fatalf("the rules file missing, not new: %v, want a refusal", err)
	}
	asNew := cfg
	asNew.New, asNew.Rules.Lease = true, cfg.Rules.Lease*3
	before = dirFiles(t, cfg.LogDir)
	if _, err := Start(asNew); !errors.Is(err, ErrNotNew) {
		t.Fatalf("the rules file missing, started as new with other rules: %v, want ErrNotNew", err)
	}
	if _, err := os.Stat(rules); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused new start recorded rules: %v", err)
	}
	if after := dirFiles(t, cfg.LogDir); !maps.Equal(after, before) {
		t.Fatalf("the refused new start changed the log: %v, then %v", before, after)
	}
	if err := os.WriteFile(rules, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []struct {
		name string
		edit func(*Config)
	}{
		{"not a peer", func(c *Config) { c.ID = 4 }},
		{"a peer twice", func(c *Config) { c.Peers = []uint64{1, 1} }},
		{"peer 0", func(c *Config) { c.Peers = []uint64{0, 1} }},
		{"a relative log dir", func(c *Config) { c.LogDir = "wal" }},
		{"a relative state dir", func(c *Config) { c.StateDir = "state" }},
		{"the state dir in the log dir", func(c *Config) { c.StateDir = filepath.Join(c.LogDir, "state") }},
		{"the log dir in the state dir", func(c *Config) { c.LogDir = filepath.Join(c.StateDir, "wal") }},
		{"the same dir", func(c *Config) { c.StateDir = c.LogDir }},
		{"no election timeout", func(c *Config) { c.ElectionTicks = 0 }},
		{"an election timeout of one tick", func(c *Config) { c.ElectionTicks = 1 }},
		{"a negative election timeout", func(c *Config) { c.ElectionTicks = -10 }},
		{"an election timeout over the most allowed", func(c *Config) { c.ElectionTicks = MaxElectionTicks + 1 }},
		{"an election timeout far over the most allowed", func(c *Config) { c.ElectionTicks = 1000 }},
	} {
		b := cfg
		bad.edit(&b)
		if _, err := Start(b); !errors.Is(err, ErrBadConfig) {
			t.Fatalf("%s: %v, want ErrBadConfig", bad.name, err)
		}
	}
	// The refusal of a timeout over the limit says why: the time a failover takes.
	over := cfg
	over.ElectionTicks = MaxElectionTicks + 1
	if _, err := Start(over); err == nil || !strings.Contains(err.Error(), "ElectionTicks is 101, over the most allowed, 100: a failover waits for a follower's election timeout") {
		t.Fatalf("an election timeout of 101 ticks: %v, want a refusal that names the limit and the failover", err)
	}
	n, err = Start(cfg)
	if err != nil {
		t.Fatalf("the same rules: %v", err)
	}
	if err := n.Stop(); err != nil {
		t.Fatal(err)
	}
}

// dirFiles maps each file in dir to its contents (names and bytes only: not times or
// other metadata).
func dirFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = string(b)
	}
	return out
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("not within 10 s")
		}
		time.Sleep(testTick)
	}
}

// The leader's Expire commands end a lease that is not renewed, on every replica.
func TestExpireEndsLeases(t *testing.T) {
	rules := assign.Config{Lease: 20 * testTick, KeyRetention: time.Hour, MaxClockSkew: 5 * testTick}
	c := newCluster(t, 8, rules, 5*testTick)
	lead := c.leader()
	c.propose(lead, update("v"))
	res := c.propose(lead, assign.Command{Kind: assign.Assign, VehicleID: "v", RiderID: "r", ExpectedVersion: 1, IdempotencyKey: "k"})
	if res.Code != assign.OK || res.Assignment == nil {
		t.Fatalf("Assign: %+v", res)
	}
	id := res.Assignment.ID
	waitFor(t, func() bool {
		for _, rid := range c.ids {
			s, _ := c.nodes[rid].Status()
			if s.Applied < 2+5 { // the update, the assignment, and a few Expires after the lease
				return false
			}
		}
		return true
	})
	time.Sleep(rules.Lease + rules.MaxClockSkew + 2*c.expire)
	nodes := []*Node{c.nodes[1], c.nodes[2], c.nodes[3]}
	for _, rid := range c.ids {
		c.stop(rid)
	}
	for i, n := range nodes {
		a, ok := n.sm.Assignment(id)
		if !ok || a.State != assign.Expired {
			t.Fatalf("replica %d: the assignment is %+v (found %v), want expired", i+1, a, ok)
		}
	}
}

// An entry proposed before a restart answers no proposal made after it, though it has
// the same replica and sequence number.
func TestOldEntryAnswersNoNewProposal(t *testing.T) {
	sm, err := assign.New(assign.DefaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	n := &Node{cfg: Config{ID: 1}, sm: sm, nonce: 2, waiting: map[uint64]*proposal{}}
	p := &proposal{ctx: context.Background(), result: make(chan proposalResult, 1)}
	n.waiting[1] = p
	entryOf := func(nonce uint64, c assign.Command) *pbEntry {
		b, err := assign.EncodeCommand(c)
		if err != nil {
			t.Fatal(err)
		}
		return normalEntry(envelope(1, nonce, 1, b))
	}
	c := update("v")
	c.At = time.Now().UnixNano()
	if err := n.apply(entryOf(1, c)); err != nil { // the earlier start's, nonce 1
		t.Fatal(err)
	}
	select {
	case r := <-p.result:
		t.Fatalf("an entry of an earlier start answered the proposal: %+v", r)
	default:
	}
	c.Seq = 2
	if err := n.apply(entryOf(2, c)); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-p.result:
		if r.err != nil || r.res.Code != assign.OK {
			t.Fatalf("the proposal's own entry: %+v", r)
		}
	default:
		t.Fatal("the proposal's own entry did not answer it")
	}
}

// The fault-injecting transport loses, cuts and delays as told.
func TestFaults(t *testing.T) {
	var mu sync.Mutex // a delayed message arrives on a timer's goroutine
	var got []*pbMessage
	sink := transportFunc(func(m []*pbMessage) { mu.Lock(); got = append(got, m...); mu.Unlock() })
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(got) }
	f := NewFaults(sink, 9)
	msg := func(from, to uint64) *pbMessage { return newMessage(from, to) }
	f.Partition([]uint64{1}, []uint64{2, 3})
	f.Send([]*pbMessage{msg(1, 2), msg(2, 1), msg(2, 3), msg(3, 1)})
	if len(got) != 1 || got[0].GetFrom() != 2 || got[0].GetTo() != 3 {
		t.Fatalf("through the partition: %v", got)
	}
	f.Heal()
	got = nil
	f.Drop(0.5)
	for range 1000 {
		f.Send([]*pbMessage{msg(1, 2)})
	}
	if len(got) < 400 || len(got) > 600 {
		t.Fatalf("%d of 1000 messages through at half lost", len(got))
	}
	f.Heal()
	got = nil
	f.Delay(5*testTick, 5*testTick)
	start := time.Now()
	f.Send([]*pbMessage{msg(1, 2)})
	if count() != 0 {
		t.Fatal("a delayed message came at once")
	}
	f.Wait()
	if len(got) != 1 || time.Since(start) < 5*testTick {
		t.Fatalf("the delayed message: %d after %v", len(got), time.Since(start))
	}
}

// checked is a Transport that checks, as each message leaves its replica, that the
// replica's log already holds what the message tells the others: the entries a
// follower acknowledges, and the vote it grants. Send runs on the replica's own loop,
// so reading its storage there does not race.
type checked struct {
	t     *testing.T
	node  *atomic.Pointer[Node]
	next  Transport
	seen  *atomic.Int64 // acknowledgements and votes checked
	votes *atomic.Int64 // votes checked
	terms *termSet      // the terms of the votes checked: one per election
}

// termSet is a set of terms that several replicas' transports add to.
type termSet struct {
	mu sync.Mutex
	in map[uint64]bool
}

func (s *termSet) add(term uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.in[term] = true
}

func (s *termSet) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.in)
}

func (c checked) Send(msgs []*pb.Message) {
	n := c.node.Load()
	for _, m := range msgs {
		if n == nil || m.GetReject() {
			continue
		}
		switch m.GetType() {
		case pb.MessageType_MsgAppResp:
			if last, _ := n.st.LastIndex(); m.GetIndex() > last {
				c.t.Errorf("replica %d acknowledged entry %d with %d on disk", m.GetFrom(), m.GetIndex(), last)
			}
			c.seen.Add(1)
		case pb.MessageType_MsgVoteResp:
			if hs, _, _ := n.st.InitialState(); hs.GetVote() != m.GetTo() || hs.GetTerm() < m.GetTerm() {
				c.t.Errorf("replica %d granted a vote to %d in term %d with %+v on disk", m.GetFrom(), m.GetTo(), m.GetTerm(), hs)
			}
			c.seen.Add(1)
			c.votes.Add(1)
			c.terms.add(m.GetTerm())
		}
	}
	c.next.Send(msgs)
}

// A replica tells the others only what its log holds: it acknowledges entries and
// grants votes once they are durable. Besides the first election, the test forces
// elections (forcedElections), as etcd Raft's leadership transfer does (MsgTimeoutNow to
// a follower, which campaigns at once), while links lose messages, so that votes of
// several elections are checked, each with the log of a replica that has taken entries;
// at 50 ticks there are few elections otherwise. It counts the elections whose votes it
// checked, one per term, and fails if they are fewer than the first one and those forced
// (a lost vote can make an election take more than one term, so there may be more).
func TestMessagesFollowTheLog(t *testing.T) {
	checkMode(t)
	const forcedElections = 3
	net := NewMemNet()
	faults := NewFaults(net, 10)
	var seen, votes atomic.Int64
	terms := &termSet{in: map[uint64]bool{}}
	ids := []uint64{1, 2, 3}
	ptrs := map[uint64]*atomic.Pointer[Node]{}
	nodes := map[uint64]*Node{}
	c := &cluster{t: t, ids: ids, net: net, faults: faults, nodes: nodes}
	t.Cleanup(func() {
		for _, n := range nodes {
			_ = n.Stop()
		}
		faults.Wait()
		c.reportStalls()
	})
	for _, id := range ids {
		ptrs[id] = &atomic.Pointer[Node]{}
		dir := t.TempDir()
		n, err := Start(Config{ID: id, Peers: ids, New: true, LogDir: filepath.Join(dir, "wal"), StateDir: filepath.Join(dir, "state"),
			FS: wal.OS{}, Rules: assign.DefaultConfig, Transport: checked{t, ptrs[id], faults, &seen, &votes, terms}, Tick: testTick,
			ElectionTicks: testElectionTicks, ExpireEvery: never, NoBatch: batchOff()})
		if err != nil {
			t.Fatal(err)
		}
		ptrs[id].Store(n)
		nodes[id] = n
		c.started = append(c.started, n)
		net.Join(id, n)
	}
	// force makes a follower campaign, and waits for a leader of a later term. Its
	// MsgTimeoutNow, handed to Step as from the leader, counts in the follower's stalls
	// as a message from the leader.
	force := func() {
		lead := c.leader()
		was, _ := c.nodes[lead].Status()
		f := follower(c, lead)
		s, _ := c.nodes[f].Status()
		c.nodes[f].Step(&pb.Message{Type: pb.MessageType_MsgTimeoutNow.Enum(), From: proto.Uint64(lead), To: proto.Uint64(f), Term: proto.Uint64(s.Term)})
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(testTick) {
			if s, _ := c.nodes[c.leader()].Status(); s.Term > was.Term {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("no election within 20 s of a MsgTimeoutNow to replica %d (leader %d at term %d)", f, lead, was.Term)
			}
		}
	}
	faults.Drop(0.1)
	for i := range 20 {
		if i%5 == 4 && i/5 < forcedElections {
			force()
		}
		c.proposeRetrying(update(fmt.Sprint("v", i)))
	}
	faults.Heal()
	c.settle(20)
	if seen.Load() < 20 {
		t.Fatalf("%d acknowledgements and votes checked; the test needs more", seen.Load())
	}
	if votes.Load() == 0 {
		t.Fatal("no vote was checked; the test needs at least one")
	}
	t.Logf("%d votes checked, in %d elections (terms)", votes.Load(), terms.len())
	if got := terms.len(); got < 1+forcedElections {
		t.Fatalf("votes checked in %d elections, fewer than the first and the %d forced", got, forcedElections)
	}
}

// A command larger than an entry may be is refused before it reaches Raft.
func TestTooBigIsRefused(t *testing.T) {
	c := newCluster(t, 11, assign.DefaultConfig, never)
	lead := c.leader()
	c.propose(lead, update("first"))
	small := update("a vehicle whose ID makes the entry larger than the limit")
	dated := small
	dated.At = time.Now().UnixNano() // as Propose dates it: the time is part of the entry
	b, _ := assign.EncodeCommand(dated)
	limit := envelopeHead + len(b) - 1
	c.nodes[lead].maxEntry = limit // set before the loop reads it again: the next proposal comes through a channel
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.nodes[lead].Propose(ctx, small); !errors.Is(err, ErrTooBig) {
		t.Fatalf("a command over the limit: %v, want ErrTooBig", err)
	}
	c.nodes[lead].maxEntry = limit + 1
	if res := c.propose(lead, small); res.Code != assign.OK {
		t.Fatalf("a command at the limit: %+v", res)
	}
}

// A proposal whose caller stopped waiting is forgotten. The proposals are a follower's,
// forwarded over links that lose them (to every other replica, so that a leader change
// cannot carry them): the leader does not change, so only the expire tick's sweep can
// forget them.
func TestAbandonedProposalsAreForgotten(t *testing.T) {
	c := newCluster(t, 12, assign.DefaultConfig, 20*testTick)
	lead := c.leader()
	c.propose(lead, update("first"))
	c.settle(1)
	f := follower(c, lead)
	c.cutOff(f)
	for i := range 5 {
		ctx, cancel := context.WithTimeout(context.Background(), 3*testTick)
		if _, err := c.nodes[f].Propose(ctx, update(fmt.Sprint("lost", i))); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a proposal whose forward was lost: %v, want the deadline", err)
		}
		cancel()
	}
	if s, _ := c.nodes[f].Status(); s.Waiting == 0 {
		t.Log("the sweep came before the check; the proposals were forgotten")
	}
	waitFor(t, func() bool { s, _ := c.nodes[f].Status(); return s.Waiting == 0 })
	if s, _ := c.nodes[f].Status(); s.Lead != lead {
		t.Fatalf("the leader changed (to %d), which would also have ended the proposals", s.Lead)
	}
}

// A follower cut off from every other replica loses the proposals it forwards whichever
// replica leads. Here the leadership moves to the third replica first (as etcd Raft's
// leadership transfer does it, with MsgTimeoutNow), so the follower forwards to a replica
// other than the leader it had when it was cut off; its proposals still end at their
// deadline. (That they are then forgotten is the test above's.)
func TestForwardsAreLostWhicheverReplicaLeads(t *testing.T) {
	c := newCluster(t, 14, assign.DefaultConfig, never)
	lead := c.leader()
	c.propose(lead, update("first"))
	c.settle(1) // the same log everywhere, so the third replica can win the election
	f := follower(c, lead)
	var other uint64
	for _, id := range c.ids {
		if id != lead && id != f {
			other = id
		}
	}
	c.cutOff(f)
	s, _ := c.nodes[other].Status()
	c.nodes[other].Step(&pb.Message{Type: pb.MessageType_MsgTimeoutNow.Enum(), From: proto.Uint64(lead),
		To: proto.Uint64(other), Term: proto.Uint64(s.Term)})
	moved := func() bool { s, _ := c.nodes[other].Status(); return s.IsLeader }
	for deadline := time.Now().Add(10 * time.Second); !moved(); time.Sleep(testTick) {
		if time.Now().After(deadline) {
			t.Fatalf("the leadership did not move to replica %d within 10 s", other)
		}
	}
	if got := c.leader(); got != other { // every replica, the cut one too, names the new leader
		t.Fatalf("replica %d leads after the move, not %d", got, other)
	}
	for i := range 5 {
		ctx, cancel := context.WithTimeout(context.Background(), 3*testTick)
		_, err := c.nodes[f].Propose(ctx, update(fmt.Sprint("lost", i)))
		switch {
		case err == nil:
			t.Fatal("a proposal forwarded to the new leader over a cut link was committed, want the deadline")
		case !errors.Is(err, context.DeadlineExceeded):
			t.Fatalf("a proposal over a cut link ended with %v, want the deadline (a leader change or a drop, not a leak)", err)
		}
		cancel()
	}
	if s, _ := c.nodes[f].Status(); s.Lead != other {
		t.Fatalf("the leader changed again (to %d) between or after the proposals", s.Lead)
	}
}

// follower returns a running replica other than lead.
func follower(c *cluster, lead uint64) uint64 {
	for _, id := range c.running() {
		if id != lead {
			return id
		}
	}
	c.t.Fatal("no follower")
	return 0
}

// cutOff loses everything f sends to every other replica, whichever of them leads, so
// that a proposal f forwards is lost even if the leader changes. f still hears the
// others, so it knows who leads. Cutting only the link to the leader of the moment is not
// enough: after a leader change, f forwards to the new leader over a link that works.
func (c *cluster) cutOff(f uint64) {
	for _, id := range c.ids {
		if id != f {
			c.faults.Cut(f, id)
		}
	}
}

// A proposal with no deadline of its own ends after ProposeTimeout: here a follower's,
// forwarded over links that lose it (cutOff).
func TestProposeTimeoutBoundsAWait(t *testing.T) {
	c := newCluster(t, 13, assign.DefaultConfig, never)
	lead := c.leader()
	f := follower(c, lead)
	c.stop(f)
	c.proposeTimeout = 30 * testTick
	if err := c.start(f, false); err != nil {
		t.Fatal(err)
	}
	c.leader()
	c.cutOff(f)
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		_, err := c.nodes[f].Propose(context.Background(), update("lost"))
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a lost proposal with no deadline: %v, want the deadline", err)
		}
		if took := time.Since(start); took < c.proposeTimeout {
			t.Fatalf("it ended after %v, before ProposeTimeout (%v)", took, c.proposeTimeout)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a lost proposal with no deadline still waits after 5 s")
	}
}

// A leader cut off from the others steps down (CheckQuorum), and a proposal waiting
// on it learns that its outcome is unknown, long before its own deadline. Retried
// through the new leader with the same command, it is applied; a first retry that
// finds it applied already (STALE_SEQ) fails the test.
func TestCutOffLeaderStepsDown(t *testing.T) {
	c := newCluster(t, 14, assign.DefaultConfig, never, productionTimeout)
	requireProductionTimeout(t, c)
	old := c.leader()
	c.propose(old, update("first"))
	c.settle(1)
	c.faults.Isolate(old, c.ids)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	cmd := update("cut-off")
	_, err := c.nodes[old].Propose(ctx, cmd)
	if !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("a proposal to a cut-off leader: %v, want ErrOutcomeUnknown", err)
	}
	// CheckQuorum steps the leader down at the end of the first election timeout of its
	// ticks it spends cut off, which ends within two of them; three is the bound (at the
	// 10 ms tick this test had before #42, it was 3 s, 300 ticks).
	if took, bound := time.Since(start), 3*time.Duration(c.electionTicks)*c.tick; took > bound {
		t.Fatalf("the cut-off leader took %v to give up, over three election timeouts (%v)", took, bound)
	}
	if s, _ := c.nodes[old].Status(); s.IsLeader {
		t.Fatal("the cut-off leader still leads")
	}
	c.faults.Heal()
	if tries := c.proposeRetrying(cmd); tries == 1 {
		t.Log("the retry was applied on its first try: the cut-off proposal had not been")
	}
	c.settle(2)
	for _, m := range c.stopAndCompare() {
		if _, ok := m.Vehicle("cut-off"); !ok {
			t.Fatal("the retried command is missing")
		}
	}
}

// A follower cut off for many election timeouts, then back, does not unseat the leader
// or raise the term (PreVote): it never won a pre-vote, so it never raised its own.
//
// The update after the heal goes to the leader at once, as the replica that was cut off
// comes back. It is sent again with the same command (the same vehicle and seq) only
// when its outcome is unknown, or when Raft dropped it (which proposes nothing); any
// other error fails the test, as before. An unknown outcome means the leader or the
// term changed, so such a run still fails below, on the term itself and with every
// replica's state in the message, not on the proposal; and an unknown outcome with
// neither changed fails it too. The update must take effect exactly once: sent once
// more on purpose it is refused, and every replica holds the vehicle as one update
// leaves it.
func TestRejoiningReplicaKeepsTheTerm(t *testing.T) {
	c := newCluster(t, 15, assign.DefaultConfig, never, productionTimeout)
	requireProductionTimeout(t, c)
	lead := c.leader()
	c.propose(lead, update("first"))
	c.settle(1)
	before, _ := c.nodes[lead].Status()
	f := follower(c, lead)
	c.faults.Isolate(f, c.ids)
	time.Sleep(100 * c.tick) // five to ten election timeouts
	cut, _ := c.nodes[f].Status()
	c.faults.Heal()
	if cut.Term != before.Term {
		t.Fatalf("replica %d was at term %d after the cut; before it: term %d", f, cut.Term, before.Term)
	}
	cmd := update("second")
	tries, unknown, via := 0, 0, lead
	for deadline := time.Now().Add(10 * time.Second); ; {
		tries++
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		res, err := c.nodes[via].Propose(ctx, cmd)
		cancel()
		if err == nil && (res.Code == assign.OK || unknown > 0 && res.Code == assign.StaleSeq) {
			c.checkResult(cmd, res)
			break
		}
		switch {
		case err == nil:
			t.Fatalf("the update after the heal, try %d: %+v", tries, res)
		case errors.Is(err, ErrDropped) && time.Now().Before(deadline):
			time.Sleep(testTick) // nothing was proposed
		case errors.Is(err, ErrOutcomeUnknown) && time.Now().Before(deadline):
			unknown++
			via = c.leader()
		default:
			t.Fatalf("replica %d: the update after the heal, try %d: %v", via, tries, err)
		}
	}
	c.settle(2)
	time.Sleep(30 * c.tick)
	var all []string
	changed := false
	for _, id := range c.ids {
		s, _ := c.nodes[id].Status()
		all = append(all, fmt.Sprintf("replica %d: term %d, leader %d", id, s.Term, s.Lead))
		changed = changed || s.Term != before.Term || s.Lead != lead
	}
	if changed {
		t.Fatalf("the term or the leader changed; before the cut: term %d, leader %d; replica %d was cut off; the update after the heal took %d tries, %d with an unknown outcome; now: %s",
			before.Term, lead, f, tries, unknown, strings.Join(all, "; "))
	}
	if unknown > 0 {
		t.Fatalf("%d of %d tries of the update after the heal had an unknown outcome, but the term and the leader did not change", unknown, tries)
	}
	if res := c.propose(c.leader(), cmd); res.Code != assign.StaleSeq {
		t.Fatalf("the update sent again on purpose gave %v, want STALE_SEQ: %+v", res.Code, res)
	}
	c.settle(3)
	for _, m := range c.stopAndCompare() {
		for _, id := range []string{"first", "second"} {
			want := assign.Vehicle{ID: id, Status: assign.Available, Version: 1, LastSeq: 1, Reported: assign.Available}
			if v, ok := m.Vehicle(id); !ok || v != want {
				t.Fatalf("after %d tries vehicle %s is held as %+v (present: %v), want %+v", tries, id, v, ok, want)
			}
		}
	}
}

// A snapshot a leader sends that the replica can't restore stops it with
// ErrBadSnapshot, before the snapshot reaches its log: one whose data does not decode,
// one made with other timing rules, and one whose data holds another configuration
// than its metadata.
func TestBadSnapshotIsRefused(t *testing.T) {
	// The first subtest is TestSnapshotIsRefused as it was before snapshots could be
	// installed, unchanged but for the error's name: ErrSnapshot became ErrBadSnapshot.
	t.Run("undecodable", func(t *testing.T) {
		c := newCluster(t, 16, assign.DefaultConfig, never)
		lead := c.leader()
		c.propose(lead, update("first"))
		c.settle(1)
		f := follower(c, lead)
		s, _ := c.nodes[f].Status()
		snap := &pb.Snapshot{Data: []byte("state"), Metadata: &pb.SnapshotMetadata{Index: proto.Uint64(100), Term: proto.Uint64(s.Term),
			ConfState: &pb.ConfState{Voters: c.ids}}}
		c.nodes[f].Step(&pb.Message{Type: pb.MessageType_MsgSnap.Enum(), From: proto.Uint64(lead), To: proto.Uint64(f),
			Term: proto.Uint64(s.Term), Snapshot: snap})
		select {
		case <-c.nodes[f].Done():
		case <-time.After(5 * time.Second):
			t.Fatal("the replica handed a snapshot still runs")
		}
		if err := c.nodes[f].Err(); !errors.Is(err, ErrBadSnapshot) {
			t.Fatalf("the replica stopped with %v, want ErrBadSnapshot", err)
		}
		c.net.Leave(f)
		c.nodes[f] = nil
		st, err := OpenStorage(wal.OS{}, filepath.Join(c.dirs[f], "wal"), false)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		if got, _ := st.Snapshot(); got.GetMetadata().GetIndex() != 0 {
			t.Fatalf("the refused snapshot reached the log: index %d", got.GetMetadata().GetIndex())
		}
	})
	other := assign.DefaultConfig
	other.Lease *= 2
	m, err := assign.New(other)
	if err != nil {
		t.Fatal(err)
	}
	otherRules, err := encodeSnapshot(&pb.ConfState{Voters: []uint64{1, 2, 3}}, m.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	m, err = assign.New(assign.DefaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	otherConf, err := encodeSnapshot(&pb.ConfState{Voters: []uint64{1, 2}}, m.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"other rules": otherRules, "other configuration": otherConf} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, 16, assign.DefaultConfig, never)
			lead := c.leader()
			c.propose(lead, update("first"))
			c.settle(1)
			f := follower(c, lead)
			s, _ := c.nodes[f].Status()
			snap := &pb.Snapshot{Data: data, Metadata: &pb.SnapshotMetadata{Index: proto.Uint64(100), Term: proto.Uint64(s.Term),
				ConfState: &pb.ConfState{Voters: c.ids}}}
			c.nodes[f].Step(&pb.Message{Type: pb.MessageType_MsgSnap.Enum(), From: proto.Uint64(lead), To: proto.Uint64(f),
				Term: proto.Uint64(s.Term), Snapshot: snap})
			select {
			case <-c.nodes[f].Done():
			case <-time.After(5 * time.Second):
				t.Fatal("the replica handed a bad snapshot still runs")
			}
			if err := c.nodes[f].Err(); !errors.Is(err, ErrBadSnapshot) {
				t.Fatalf("the replica stopped with %v, want ErrBadSnapshot", err)
			}
			c.net.Leave(f)
			c.nodes[f] = nil
			st, err := OpenStorage(wal.OS{}, filepath.Join(c.dirs[f], "wal"), false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close() }()
			if got, _ := st.Snapshot(); got.GetMetadata().GetIndex() != 0 {
				t.Fatalf("the refused snapshot reached the log: index %d", got.GetMetadata().GetIndex())
			}
		})
	}
}

// The envelope is JSON, which escapes <, >, & and U+2028 inside the machine's bytes and
// compacts them: a state holding them still restores to the same state.
func TestSnapshotWithCharactersJSONEscapes(t *testing.T) {
	m, err := assign.New(assign.DefaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	id := "<v&1>\u2028\u2029"
	c := update(id)
	c.At = 1
	if _, err := m.Apply(1, c); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Vehicle(id); !ok {
		t.Fatal("the update was not applied")
	}
	cs := &pb.ConfState{Voters: []uint64{1, 2, 3}}
	data, err := encodeSnapshot(cs, m.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	got, err := restore(assign.DefaultConfig, &pb.Snapshot{Data: data, Metadata: &pb.SnapshotMetadata{Index: proto.Uint64(1), Term: proto.Uint64(1), ConfState: cs}})
	if err != nil {
		t.Fatalf("restoring: %v", err)
	}
	if _, ok := got.Vehicle(id); !ok {
		t.Error("the vehicle is not in the restored state")
	}
	if !bytes.Equal(got.Snapshot(), m.Snapshot()) {
		t.Error("the restored state differs from the one snapshotted")
	}
}

// A snapshot's data is versioned: a later format, or a field this version does not
// know, is refused; the configuration and the machine's bytes come back as they went.
func TestSnapshotDataFormat(t *testing.T) {
	cs := &pb.ConfState{Voters: []uint64{3, 1, 2}, Learners: []uint64{4}}
	b, err := encodeSnapshot(cs, []byte(`{"m":1}`))
	if err != nil {
		t.Fatal(err)
	}
	got, machine, err := decodeSnapshot(b)
	if err != nil || !sameConf(got, cs) || string(machine) != `{"m":1}` {
		t.Fatalf("round trip: %v, %s, %v", got, machine, err)
	}
	for _, bad := range []string{`{"format":2,"voters":[1],"machine":{}}`, `{"format":0,"voters":[1],"machine":{}}`,
		`{"format":1,"voters":[1],"machine":{},"extra":1}`, `not json`,
		`{"format":1,"voters":[1],"machine":{}}{"format":1}`, `{"format":1,"voters":[1],"machine":{}} x`} {
		if _, _, err := decodeSnapshot([]byte(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	if sameConf(cs, &pb.ConfState{Voters: []uint64{1, 2}}) || !sameConf(cs, &pb.ConfState{Voters: []uint64{1, 2, 3}, Learners: []uint64{4}}) {
		t.Error("sameConf compares members wrongly")
	}
	// Each part of a configuration counts on its own: two that differ only in it differ.
	base := pb.ConfState{Voters: []uint64{1, 2, 3}}
	for name, other := range map[string]*pb.ConfState{
		"learners":        {Voters: base.Voters, Learners: []uint64{4}},
		"outgoing voters": {Voters: base.Voters, VotersOutgoing: []uint64{1, 2}},
		"next learners":   {Voters: base.Voters, LearnersNext: []uint64{5}},
		"auto leave":      {Voters: base.Voters, AutoLeave: proto.Bool(true)},
	} {
		if sameConf(&base, other) || sameConf(other, &base) {
			t.Errorf("sameConf ignores the %s", name)
		}
		b, err := encodeSnapshot(other, []byte(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if got, _, err := decodeSnapshot(b); err != nil || !sameConf(got, other) {
			t.Errorf("the %s do not survive the round trip: %v, %v", name, got, err)
		}
	}
}

// snapshotted starts a cluster that snapshots every 20 entries, keeping 5.
func snapshotted(c *cluster) { c.snapshotEvery, c.keepEntries = 20, 5 }

// lagBehindASnapshot stops a follower, then commits 100 updates without it, until the
// leader's log no longer holds the entries it lacks. It returns the follower.
//
// Each update is proposed once, and sent again only if Raft dropped it, which leaves
// no entry: so the log then holds exactly 100 commands, which the lagging-snapshot test
// checks. A try sent again after its time ran out (as proposeRetrying does) can find
// the first one already in the leader's log: both entries can then be committed, the
// second applied as a refusal (STALE_SEQ), and the replicas apply 101 commands. A try
// whose outcome is unknown fails the test here instead.
func lagBehindASnapshot(t *testing.T, c *cluster) uint64 {
	t.Helper()
	lead := c.leader()
	lag := follower(c, lead)
	c.stop(lag)
	for i := range 100 {
		if res := c.propose(lead, update(fmt.Sprint("v", i))); res.Code != assign.OK {
			t.Fatalf("update %d: %+v", i, res)
		}
	}
	c.settle(100)
	lead = c.leader()
	if s, _ := c.nodes[lead].Status(); s.Snapshot < 80 {
		t.Fatalf("after 100 commands the leader's latest snapshot is at %d", s.Snapshot)
	}
	if fi, _ := c.nodes[lead].st.FirstIndex(); fi < 50 {
		t.Fatalf("the leader's log still starts at %d: it was not compacted", fi)
	}
	return lag
}

// A replica that fell behind the leader's compacted log catches up from a snapshot,
// and ends with the same state as the others. Every replica restarted then starts from
// its own snapshot, its log beginning after it, and the group goes on.
func TestLaggingReplicaCatchesUpFromASnapshot(t *testing.T) {
	c := newClusterOn(t, 21, assign.DefaultConfig, never, func(uint64) wal.FS { return wal.OS{} }, snapshotted)
	lag := lagBehindASnapshot(t, c)
	if err := c.start(lag, false); err != nil {
		t.Fatal(err)
	}
	c.settle(100)
	if s, _ := c.nodes[lag].Status(); s.Installed == 0 {
		t.Fatalf("replica %d caught up without a snapshot", lag)
	}
	for _, m := range c.stopAndCompare() {
		if m.AppliedIndex() != 100 {
			t.Fatalf("a replica applied %d commands, want 100", m.AppliedIndex())
		}
	}
	for _, id := range c.ids {
		if err := c.start(id, false); err != nil {
			t.Fatal(err)
		}
		if s, _ := c.nodes[id].Status(); s.Snapshot == 0 || s.Applied < 80 {
			t.Fatalf("replica %d restarted from snapshot %d with %d commands applied", id, s.Snapshot, s.Applied)
		}
		// On disk: the first segment, holding the log from entry 1, was compacted away,
		// the lagging replica's by its install (or a snapshot it took after it).
		if _, err := os.Stat(filepath.Join(c.dirs[id], "wal", fmt.Sprintf("%016x.wal", 1))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("replica %d restarted with its first segment still on disk (%v)", id, err)
		}
	}
	c.proposeRetrying(update("after"))
	c.settle(101)
	c.stopAndCompare()
}

// A try whose caller gives up after it reached the leader's log can still be
// committed. The same update sent again is a second entry, applied as a refusal
// (STALE_SEQ), so the vehicle is updated once and the replicas apply one command more
// than the updates that took effect. That is how a test that sends such a try again
// counts 101 commands for 100 updates (see lagBehindASnapshot). Here the commit is held
// up by dropping the followers' acknowledgements of appends, while their heartbeats
// keep the leader in place, and the caller gives up only once the leader holds the try
// as a proposal it waits on (a replica waits on a proposal once Raft took it, which on
// the leader means into its log; the check that the leader, term and applied count did
// not change, read once just after the leader waits on the try, confirms it stayed the
// leader with nothing applied), so no timing decides the outcome. On a slow machine a
// log sync or the scheduler can hold the commit up past a try's time just the same.
func TestAnUpdateSentAgainWhileInFlightIsAppliedOnce(t *testing.T) {
	var holding atomic.Bool // while set, no acknowledgement of an append reaches anyone
	hold := func(next Transport) Transport {
		return transportFunc(func(msgs []*pb.Message) {
			kept := msgs[:0:0]
			for _, m := range msgs {
				if !holding.Load() || m.GetType() != pb.MessageType_MsgAppResp {
					kept = append(kept, m)
				}
			}
			next.Send(kept)
		})
	}
	c := newClusterOn(t, 24, assign.DefaultConfig, never, func(uint64) wal.FS { return wal.OS{} }, func(c *cluster) { c.wrap = hold })
	lead := c.leader()
	if res := c.propose(lead, update("first")); res.Code != assign.OK {
		t.Fatalf("the first update: %+v", res)
	}
	c.settle(1)
	before, _ := c.nodes[lead].Status()

	// The first try: proposed, and given up once the leader waits on it, which it does
	// only after Raft took it into the leader's log.
	cmd := update("car")
	holding.Store(true)
	// Its own deadline, well past the wait below: the try ends only when given up, not
	// after the cluster's ProposeTimeout, however slow the machine.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	tried := make(chan error, 1)
	go func() {
		_, err := c.nodes[lead].Propose(ctx, cmd)
		tried <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(testTick) {
		if s, _ := c.nodes[lead].Status(); s.Waiting == before.Waiting+1 {
			break
		}
		select {
		case err := <-tried:
			cancel()
			t.Fatalf("the first try ended before the leader waited on it: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("the leader did not take the first try within 10 s: %v", <-tried)
		}
	}
	if s, _ := c.nodes[lead].Status(); s.Lead != lead || s.Term != before.Term || s.Applied != before.Applied {
		cancel()
		t.Fatalf("while the acknowledgements were held: %+v; before: %+v", s, before)
	}
	cancel()
	if err := <-tried; !errors.Is(err, context.Canceled) {
		t.Fatalf("the first try, given up with no append acknowledged, ended with %v; want it canceled", err)
	}
	holding.Store(false)
	if res := c.propose(lead, cmd); res.Code != assign.StaleSeq {
		t.Fatalf("the same update sent again gave %v, want STALE_SEQ: %+v", res.Code, res)
	}
	c.settle(before.Applied + 2)
	for _, m := range c.stopAndCompare() {
		if m.AppliedIndex() != before.Applied+2 {
			t.Fatalf("%d commands applied, want %d: %d before, then the try and the update sent again", m.AppliedIndex(), before.Applied+2, before.Applied)
		}
		want := assign.Vehicle{ID: "car", Status: assign.Available, Version: 1, LastSeq: 1, Reported: assign.Available}
		if v, ok := m.Vehicle("car"); !ok || v != want {
			t.Fatalf("vehicle car is held as %+v (present: %v), want %+v", v, ok, want)
		}
	}
}

// A follower that installs a snapshot answers the proposals it still waits on. Their
// entries may be in the snapshot, which it never applies one by one, so it would not
// learn their results, and each caller would wait until it gave up. The outcome is
// unknown (ErrCoveredBySnapshot): an assign sent again with its key gets its first
// assignment back, and an update sent again finds the first applied.
func TestAProposalCoveredByASnapshotIsAnswered(t *testing.T) {
	var held atomic.Uint64 // while set, that replica gets no entries and no snapshots
	hold := func(next Transport) Transport {
		return transportFunc(func(msgs []*pb.Message) {
			kept := msgs[:0:0]
			for _, m := range msgs {
				if h := held.Load(); h != 0 && m.GetTo() == h &&
					(m.GetType() == pb.MessageType_MsgApp || m.GetType() == pb.MessageType_MsgSnap) {
					continue
				}
				kept = append(kept, m)
			}
			next.Send(kept)
		})
	}
	c := newClusterOn(t, 23, assign.DefaultConfig, never, func(uint64) wal.FS { return wal.OS{} }, snapshotted,
		func(c *cluster) { c.wrap = hold })
	lead := c.leader()
	lag := follower(c, lead)
	c.propose(lead, update("car"))
	c.settle(1)
	before, _ := c.nodes[lag].Status()
	held.Store(lag)

	// The follower's own commands, an update and an assign: forwarded to the leader and
	// committed by the other two replicas, while the follower, still hearing the
	// leader's heartbeats, gets none of the entries.
	own := update("own")
	ride := assign.Command{Kind: assign.Assign, VehicleID: "car", RiderID: "r", ExpectedVersion: 1, IdempotencyKey: "ride"}
	type answer struct {
		res assign.Result
		err error
	}
	answered := map[string]chan answer{"own": make(chan answer, 1), "ride": make(chan answer, 1)}
	for name, cmd := range map[string]assign.Command{"own": own, "ride": ride} {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			res, err := c.nodes[lag].Propose(ctx, cmd)
			answered[name] <- answer{res, err}
		}()
	}
	var committed uint64 // the leader's commit index once both are applied there
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(testTick) {
		s, _ := c.nodes[lead].Status()
		if s.Applied >= before.Applied+2 {
			committed = s.Commit
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the leader did not apply the follower's two commands within 10 s: %+v", s)
		}
	}
	for i := range 100 {
		c.proposeRetrying(update(fmt.Sprint("v", i)))
	}
	ls, _ := c.nodes[lead].Status()
	if ls.Snapshot <= committed || ls.Snapshot < 80 {
		t.Fatalf("after 100 commands the leader's latest snapshot is at %d; the follower's commands were committed by %d", ls.Snapshot, committed)
	}
	// Storage reads the leader's log through raft's MemoryStorage, which has a lock of
	// its own.
	if fi, _ := c.nodes[lead].st.FirstIndex(); fi < 50 {
		t.Fatalf("the leader's log still starts at %d: it was not compacted", fi)
	}
	still, _ := c.nodes[lag].Status()
	if still.Applied != before.Applied || still.Lead != lead || still.Term != before.Term {
		t.Fatalf("while held back, replica %d moved: %+v, before: %+v; the leader is %d", lag, still, before, lead)
	}
	for name, ch := range answered {
		select {
		case a := <-ch:
			t.Fatalf("the follower's %s was answered (%+v, %v) while it got no entries", name, a.res, a.err)
		default:
		}
	}

	held.Store(0)
	for name, ch := range answered {
		select {
		case a := <-ch:
			if !errors.Is(a.err, ErrCoveredBySnapshot) {
				t.Fatalf("the %s waiting on replica %d when it installed a snapshot gave %+v, %v; want ErrCoveredBySnapshot",
					name, lag, a.res, a.err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("the %s waiting on replica %d when it caught up was not answered within 10 s", name, lag)
		}
	}
	if s, _ := c.nodes[lag].Status(); s.Installed == 0 {
		t.Fatalf("replica %d caught up without a snapshot: %+v", lag, s)
	}
	// Sent again: the update finds the first applied, and the assign, with its key, gets
	// the first assignment back.
	if res := c.propose(lag, own); res.Code != assign.StaleSeq {
		t.Fatalf("the update sent again gave %+v, want STALE_SEQ", res)
	}
	again := c.propose(lag, ride)
	if again.Code != assign.OK || !again.Retried || again.Assignment == nil || again.Assignment.FencingToken != 1 {
		t.Fatalf("the assign sent again with its key gave %+v, want its first assignment (token 1), marked retried", again)
	}
	c.settle(before.Applied + 104)
	for _, m := range c.stopAndCompare() {
		car, _ := m.Vehicle("car")
		got, ok := m.Assignment(again.Assignment.ID)
		if car.FencingToken != 1 || !ok || got.IdempotencyKey != "ride" || got.FencingToken != 1 {
			t.Fatalf("vehicle car is held as %+v, assignment %s as %+v (%v): want one assignment, by the key ride", car, again.Assignment.ID, got, ok)
		}
		if v, ok := m.Vehicle("own"); !ok || v.LastSeq != 1 {
			t.Fatalf("vehicle own is held as %+v, %v", v, ok)
		}
	}
}

// A snapshot lost on its way to the follower is sent again: the leader learns that
// it was sent, probes the follower, and finds it still behind.
func TestLostSnapshotIsSentAgain(t *testing.T) {
	var dropped atomic.Bool
	drop := func(next Transport) Transport {
		return transportFunc(func(msgs []*pb.Message) {
			kept := msgs[:0:0]
			for _, m := range msgs {
				if m.GetType() == pb.MessageType_MsgSnap && dropped.CompareAndSwap(false, true) {
					continue
				}
				kept = append(kept, m)
			}
			next.Send(kept)
		})
	}
	c := newClusterOn(t, 22, assign.DefaultConfig, never, func(uint64) wal.FS { return wal.OS{} }, snapshotted,
		func(c *cluster) { c.wrap = drop })
	lag := lagBehindASnapshot(t, c)
	if err := c.start(lag, false); err != nil {
		t.Fatal(err)
	}
	c.settle(100)
	if !dropped.Load() {
		t.Fatal("no snapshot was sent, so none was lost")
	}
	if s, _ := c.nodes[lag].Status(); s.Installed == 0 {
		t.Fatalf("replica %d caught up without a snapshot", lag)
	}
	c.stopAndCompare()
}

// A new replica's first start, cut short after its log is created and closed but before
// Raft's first state reaches it, with or without its rules recorded, can be done again
// with New. A new start refused for other rules leaves no log behind. (A crash inside
// the log's creation is the log's own tests' concern.)
func TestCutShortNewStartCanBeRedone(t *testing.T) {
	newConfig := func(dir string) Config {
		return Config{ID: 1, Peers: []uint64{1}, New: true, LogDir: filepath.Join(dir, "wal"), StateDir: filepath.Join(dir, "state"),
			FS: wal.OS{}, Rules: assign.DefaultConfig, Transport: NewMemNet(), Tick: testTick, ElectionTicks: testElectionTicks, ExpireEvery: never, NoBatch: batchOff()}
	}
	checkMode(t)
	startAndLead := func(cfg Config) {
		t.Helper()
		n, err := Start(cfg)
		if err != nil {
			t.Fatalf("starting as new again: %v", err)
		}
		waitFor(t, func() bool { s, _ := n.Status(); return s.IsLeader })
		if err := n.Stop(); err != nil {
			t.Fatal(err)
		}
	}

	for _, recorded := range []bool{false, true} {
		cfg := newConfig(t.TempDir())
		st, err := OpenStorage(cfg.FS, cfg.LogDir, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		if recorded {
			if err := checkRules(cfg.StateDir, cfg.Rules, true); err != nil {
				t.Fatal(err)
			}
		}
		startAndLead(cfg)
	}

	stale := newConfig(t.TempDir())
	old := stale.Rules
	old.Lease *= 2
	if err := checkRules(stale.StateDir, old, true); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(stale); !errors.Is(err, ErrOtherRules) {
		t.Fatalf("new, with other rules recorded: %v, want ErrOtherRules", err)
	}
	if _, err := os.Stat(stale.LogDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused new start left a log directory: %v", err)
	}
}

// A state too large for a message to a follower is not snapshotted: the replica goes
// on, its log uncompacted, rather than take a snapshot no follower could receive.
func TestTooLargeStateIsNotSnapshotted(t *testing.T) {
	// Restored after the cluster's own cleanup has stopped every replica, which reads it.
	old := maxSnapshot
	t.Cleanup(func() { maxSnapshot = old })
	maxSnapshot = 100
	c := newClusterOn(t, 23, assign.DefaultConfig, never, func(uint64) wal.FS { return wal.OS{} }, snapshotted)
	for i := range 30 {
		c.proposeRetrying(update(fmt.Sprint("v", i)))
	}
	c.settle(30)
	for _, id := range c.ids {
		s, _ := c.nodes[id].Status()
		if s.Snapshot != 0 {
			t.Errorf("replica %d took a snapshot at %d of a state over the limit", id, s.Snapshot)
		}
		if s.Refused < 20 { // a snapshot is due every 20 entries: one was tried and refused
			t.Errorf("replica %d never refused a snapshot (last refused at %d)", id, s.Refused)
		}
		if first, _ := c.nodes[id].st.FirstIndex(); first != 1 {
			t.Errorf("replica %d compacted its log to %d without a snapshot", id, first)
		}
	}
	c.stopAndCompare()
}
