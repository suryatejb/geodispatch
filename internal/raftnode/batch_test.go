package raftnode

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"

	"github.com/suryatejb/geodispatch/internal/assign"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// takesBatched and takesAlone count the takes from the proposals waiting, in every
// replica the package's tests start (see proposedHook).
var takesBatched, takesAlone atomic.Int64

// onTake, when set, is also told of each take: for a test that looks at them itself.
var onTake atomic.Pointer[func(batched bool, taken int)]

func init() {
	proposedHook = func(batched bool, taken int) {
		if batched {
			takesBatched.Add(1)
		} else {
			takesAlone.Add(1)
		}
		if f := onTake.Load(); f != nil {
			(*f)(batched, taken)
		}
	}
}

// checkMode fails t, once it has ended, if a replica took proposals in the other mode
// than the tests run in (GEODISPATCH_TEST_BATCH): batched with batching off, or alone
// with it on. It counts what the replicas do, not what they were configured with. The
// package's tests run one at a time, and stop their replicas before checkMode's check
// runs (each calls it before it registers its replicas' Stop, and cleanups run last
// first: newClusterOn and TestFailedSyncStopsTheReplica do so), so the takes counted
// while t runs are its own replicas'. Tests that start replicas and make no proposal
// (the Start tests in election_test.go) don't call it: there is nothing to count.
func checkMode(t *testing.T) {
	t.Helper()
	batched, alone := takesBatched.Load(), takesAlone.Load()
	t.Cleanup(func() {
		b, a := takesBatched.Load()-batched, takesAlone.Load()-alone
		switch {
		case batchOff() && b > 0:
			t.Errorf("with batching off, the replicas took proposals batched %d times (and alone %d)", b, a)
		case !batchOff() && a > 0:
			t.Errorf("with batching on, the replicas took proposals alone %d times (and batched %d)", a, b)
		}
	})
}

// watchTakes has the takes from the proposals waiting reported to f until t ends.
func watchTakes(t *testing.T, f func(batched bool, taken int)) {
	onTake.Store(&f)
	t.Cleanup(func() { onTake.Store(nil) })
}

// heldFS counts its files' syncs, and holds each sync while hold is set: a test can keep
// a replica inside a log write while proposals wait for it.
type heldFS struct {
	wal.FS
	mu    sync.Mutex
	hold  chan struct{} // nil: a sync does not wait
	syncs atomic.Int64
	held  atomic.Int64 // syncs waiting now
}

func (h *heldFS) setHold(c chan struct{}) { h.mu.Lock(); h.hold = c; h.mu.Unlock() }

// holdSyncs holds the file system's syncs from now until the returned release is
// called, or t ends: a test that fails while syncs are held does not leave its replica
// stuck inside a sync.
func (h *heldFS) holdSyncs(t *testing.T) (release func()) {
	c := make(chan struct{})
	h.setHold(c)
	release = sync.OnceFunc(func() { h.setHold(nil); close(c) })
	t.Cleanup(release)
	return release
}

func (h *heldFS) Create(name string) (wal.File, error) {
	f, err := h.FS.Create(name)
	if err != nil {
		return nil, err
	}
	return heldFile{f, h}, nil
}

func (h *heldFS) OpenAppend(name string) (wal.File, error) {
	f, err := h.FS.OpenAppend(name)
	if err != nil {
		return nil, err
	}
	return heldFile{f, h}, nil
}

type heldFile struct {
	wal.File
	fs *heldFS
}

func (f heldFile) Sync() error {
	f.fs.mu.Lock()
	hold := f.fs.hold
	f.fs.mu.Unlock()
	if hold != nil {
		f.fs.held.Add(1)
		<-hold
		f.fs.held.Add(-1)
	}
	f.fs.syncs.Add(1)
	return f.File.Sync()
}

// oneReplica starts a group of one replica, its log on a heldFS, with batching on or
// off: one replica, so that holding its sync can't let another become the leader.
func oneReplica(t *testing.T, noBatch bool) (*Node, *heldFS) {
	t.Helper()
	dir := t.TempDir()
	fs := &heldFS{FS: wal.OS{}}
	node, err := Start(Config{ID: 1, Peers: []uint64{1}, New: true, LogDir: filepath.Join(dir, "wal"),
		StateDir: filepath.Join(dir, "state"), FS: fs, Rules: assign.DefaultConfig, Transport: NewMemNet(),
		Tick: testTick, ElectionTicks: testElectionTicks, ExpireEvery: never, NoBatch: noBatch, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.Stop() })
	waitFor(t, func() bool { s, _ := node.Status(); return s.IsLeader })
	return node, fs
}

// whileHeld proposes cmds, each from its own goroutine, while the log sync of the
// replica that takes them is held. The first is proposed alone, and the others only once
// its take waits in the held sync, so that every other one waits to be taken after it.
// The sync is released once each of those goroutines is about to propose and they have
// then had time to arrive (the sleep), and whileHeld returns once every proposal is
// answered, with each answer, in cmds' order, and how many log syncs were made after the
// release. Before, all were proposed at once, with only the sleep: on a busy machine the
// first take could hold many of them, and a test that needed the rest to fill a take
// could not (on CI, under the race detector, a take of 185 where 256 were needed).
func whileHeld(t *testing.T, node *Node, fs *heldFS, cmds []assign.Command) ([]assign.Result, int64) {
	t.Helper()
	release := fs.holdSyncs(t)
	res := make([]assign.Result, len(cmds))
	errs := make([]error, len(cmds))
	var wg sync.WaitGroup
	var started atomic.Int64
	propose := func(i int) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		started.Add(1)
		res[i], errs[i] = node.Propose(ctx, cmds[i])
	}
	wg.Go(func() { propose(0) })
	waitFor(t, func() bool { return fs.held.Load() > 0 })
	for i := 1; i < len(cmds); i++ {
		wg.Go(func() { propose(i) })
	}
	waitFor(t, func() bool { return started.Load() == int64(len(cmds)) })
	time.Sleep(300 * time.Millisecond)
	before := fs.syncs.Load()
	release()
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("proposal %d: %v", i, err)
		}
	}
	return res, fs.syncs.Load() - before
}

func updates(n int, vehicle func(i int) string) []assign.Command {
	cmds := make([]assign.Command, n)
	for i := range cmds {
		cmds[i] = update(vehicle(i))
	}
	return cmds
}

// Proposals that wait while the leader writes its log share the next Ready, and so one
// log write and sync, with batching on; with it off (NoBatch), each has its own. Each
// proposal gets its own answer: every vehicle is registered (OK), and none of the
// answers is for another's command.
func TestProposalsWaitingTogetherShareASync(t *testing.T) {
	const n = 64
	for _, noBatch := range []bool{false, true} {
		t.Run(fmt.Sprintf("NoBatch=%v", noBatch), func(t *testing.T) {
			node, fs := oneReplica(t, noBatch)
			if res, err := node.Propose(context.Background(), update("first")); err != nil || res.Code != assign.OK {
				t.Fatalf("the first proposal: %v, %v", res.Code, err)
			}
			res, syncs := whileHeld(t, node, fs, updates(n, func(i int) string { return fmt.Sprintf("v%d", i) }))
			for i, r := range res {
				if want := fmt.Sprintf("v%d", i); r.Code != assign.OK || r.Vehicle == nil || r.Vehicle.ID != want {
					t.Fatalf("%s: answered %v for vehicle %v", want, r.Code, r.Vehicle)
				}
			}
			// Every vehicle is in the stopped replica's state machine.
			if err := node.Stop(); err != nil {
				t.Fatal(err)
			}
			for i := range n {
				if _, ok := node.sm.Vehicle(fmt.Sprintf("v%d", i)); !ok {
					t.Fatalf("v%d is not registered", i)
				}
			}
			t.Logf("%d proposals made durable with %d log syncs", n, syncs)
			switch {
			case noBatch && syncs < n:
				t.Fatalf("with NoBatch, %d proposals took %d syncs: fewer than one each", n, syncs)
			case !noBatch && syncs > n/4:
				t.Fatalf("with batching, %d proposals that waited together took %d syncs, over %d", n, syncs, n/4)
			}
		})
	}
}

// A take from the proposals waiting holds at most maxBatch of them, and stops taking
// once its entries reach maxSizePerMsg bytes: the entry that reaches it is in the take,
// so entries of over half that size go two to a take.
func TestATakeIsBounded(t *testing.T) {
	cases := []struct {
		name  string
		cmds  []assign.Command
		bound int
	}{
		{"by count", updates(maxBatch+44, func(i int) string { return fmt.Sprintf("v%d", i) }), maxBatch},
		// The vehicle IDs are too long to be registered: the answer is a refusal, made
		// once the entry is applied, as for any other.
		{"by size", updates(8, func(i int) string { return fmt.Sprintf("v%d-%s", i, strings.Repeat("x", maxSizePerMsg/2)) }), 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node, fs := oneReplica(t, false)
			if res, err := node.Propose(context.Background(), update("first")); err != nil || res.Code != assign.OK {
				t.Fatalf("the first proposal: %v, %v", res.Code, err)
			}
			var mu sync.Mutex
			largest := 0
			watchTakes(t, func(_ bool, taken int) { mu.Lock(); largest = max(largest, taken); mu.Unlock() })
			whileHeld(t, node, fs, tc.cmds)
			mu.Lock()
			defer mu.Unlock()
			t.Logf("%d proposals: the largest take held %d", len(tc.cmds), largest)
			switch {
			case largest > tc.bound:
				t.Fatalf("a take held %d proposals, over the bound of %d", largest, tc.bound)
			case largest < tc.bound:
				t.Fatalf("no take reached the bound of %d (the largest held %d): the test did not reach it", tc.bound, largest)
			}
		})
	}
}

// appCounter counts the append messages that carry entries, and the entries they carry.
type appCounter struct {
	next       Transport
	on         *atomic.Bool
	apps, ents *atomic.Int64
}

func (a appCounter) Send(msgs []*pb.Message) {
	if a.on.Load() {
		for _, m := range msgs {
			if m.GetType() == pb.MessageType_MsgApp && len(m.GetEntries()) > 0 {
				a.apps.Add(1)
				a.ents.Add(int64(len(m.GetEntries())))
			}
		}
	}
	a.next.Send(msgs)
}

// In a group of three, the proposals of one take go to each follower together, in one
// append message, where proposing them one at a time would send one message for each:
// with batching on, 64 proposals that wait together reach the two followers in a few
// messages; with it off, in one for each proposal and follower. The leader's sync is
// held while they arrive; the replicas tick every 100 ms, so that the leader, unable to
// tick while it is held, stays the leader.
func TestATakeGoesToEachFollowerInOneAppend(t *testing.T) {
	const n = 64
	for _, noBatch := range []bool{false, true} {
		t.Run(fmt.Sprintf("NoBatch=%v", noBatch), func(t *testing.T) {
			var on atomic.Bool
			var apps, ents atomic.Int64
			fss := map[uint64]*heldFS{}
			c := newClusterOn(t, 21, assign.DefaultConfig, never, func(id uint64) wal.FS {
				fss[id] = &heldFS{FS: wal.OS{}}
				return fss[id]
			}, func(c *cluster) {
				c.noBatch, c.tick, c.checked = noBatch, 100*time.Millisecond, true // the test sets the mode itself
				c.wrap = func(tr Transport) Transport { return appCounter{tr, &on, &apps, &ents} }
			})
			lead := c.leader()
			c.propose(lead, update("first"))
			c.settle(1)
			on.Store(true)
			_, _ = whileHeld(t, c.nodes[lead], fss[lead], updates(n, func(i int) string { return fmt.Sprintf("v%d", i) }))
			c.settle(n + 1)
			on.Store(false)
			if s, _ := c.nodes[lead].Status(); !s.IsLeader {
				t.Fatalf("replica %d stopped being the leader: the test needs it to stay", lead)
			}
			t.Logf("%d proposals reached the followers in %d append messages, with %d entries", n, apps.Load(), ents.Load())
			if ents.Load() < 2*n {
				t.Fatalf("the append messages carried %d entries: fewer than the %d proposals to each of 2 followers", ents.Load(), n)
			}
			switch {
			case noBatch && apps.Load() < n:
				t.Fatalf("with NoBatch, %d proposals took %d append messages: fewer than one each", n, apps.Load())
			case !noBatch && apps.Load() > 16:
				t.Fatalf("with batching, %d proposals that waited together took %d append messages to 2 followers, over 16", n, apps.Load())
			}
		})
	}
}

// A take that holds a proposal prepare refuses (its entry is over the limit) answers it
// with ErrTooBig and leaves its entry out, and it is not left waiting; every other
// proposal of the take is answered with its own command's result. The first proposal
// waits in the held sync, and the others, the refused one among them, wait to be taken
// together once it is released.
func TestATakeWithARefusedProposal(t *testing.T) {
	const n, tooBig, limit = 16, 7, 256
	node, fs := oneReplica(t, false)
	if res, err := node.Propose(context.Background(), update("first")); err != nil || res.Code != assign.OK {
		t.Fatalf("the first proposal: %v, %v", res.Code, err)
	}
	node.maxEntry = limit // set before the loop reads it again: the next proposal comes through a channel
	var mu sync.Mutex
	largest := 0
	watchTakes(t, func(_ bool, taken int) { mu.Lock(); largest = max(largest, taken); mu.Unlock() })
	cmds := updates(n, func(i int) string { return fmt.Sprintf("v%d", i) })
	cmds[tooBig] = update("v7-" + strings.Repeat("x", limit))
	res := make([]assign.Result, n)
	errs := make([]error, n)
	propose := func(i int) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		res[i], errs[i] = node.Propose(ctx, cmds[i])
	}
	release := fs.holdSyncs(t)
	var wg sync.WaitGroup
	wg.Go(func() { propose(0) })
	waitFor(t, func() bool { return fs.held.Load() > 0 })
	// As in whileHeld: every goroutine about to propose, then time for them to arrive.
	var started atomic.Int64
	for i := 1; i < n; i++ {
		wg.Go(func() { started.Add(1); propose(i) })
	}
	waitFor(t, func() bool { return started.Load() == n-1 })
	time.Sleep(300 * time.Millisecond)
	release()
	wg.Wait()
	for i := range cmds {
		want := fmt.Sprintf("v%d", i)
		switch {
		case i == tooBig && !errors.Is(errs[i], ErrTooBig):
			t.Errorf("the proposal over the limit: %v, %v; want ErrTooBig", res[i].Code, errs[i])
		case i != tooBig && (errs[i] != nil || res[i].Code != assign.OK || res[i].Vehicle == nil || res[i].Vehicle.ID != want):
			t.Errorf("%s: answered %v for vehicle %v, error %v", want, res[i].Code, res[i].Vehicle, errs[i])
		}
	}
	// Each answered proposal has left the waiting ones, and the refused one never joined.
	if s, _ := node.Status(); s.Waiting != 0 {
		t.Errorf("%d proposals still waiting after every one was answered", s.Waiting)
	}
	mu.Lock()
	defer mu.Unlock()
	if largest < n-1 {
		t.Fatalf("the largest take held %d proposals, not the %d that waited: the test did not take the refused one with the others", largest, n-1)
	}
}

// propSizes records each proposal message a replica sends (a follower forwarding its
// proposals to the leader): who sent it, how many entries it holds, their data's total
// size, and its encoded size.
type propSizes struct {
	next Transport
	mu   *sync.Mutex
	seen *[]propSize
}

type propSize struct {
	from                   uint64
	entries, data, encoded int
}

func (p propSizes) Send(msgs []*pb.Message) {
	for _, m := range msgs {
		if m.GetType() == pb.MessageType_MsgProp {
			d := 0
			for _, e := range m.GetEntries() {
				d += len(e.GetData())
			}
			p.mu.Lock()
			*p.seen = append(*p.seen, propSize{m.GetFrom(), len(m.GetEntries()), d, proto.Size(m)})
			p.mu.Unlock()
		}
	}
	p.next.Send(msgs)
}

// A follower forwards the proposals of a take to its leader in proposal messages, which
// Raft never splits: so each must hold entries of at most maxSizePerMsg bytes in all, or
// a single entry, as Raft's own append messages do, for the transport to carry it
// (MaxMessage). Here proposals of 0.4 of maxSizePerMsg each wait together at a follower
// whose log sync is held: a take of three reaches maxSizePerMsg, and its third goes in a
// message of its own. Batching is on whatever the tests' mode: the test needs takes. It
// fails unless some take held three or more, so that it can't pass without a split. The
// check against MaxMessage can't fail with entries this small, and the in-memory network
// enforces no limit: that a message within maxSizePerMsg of data, or of one entry, fits
// MaxMessage follows from MaxMessage's definition, not from this test.
func TestAFollowerForwardsATakeWithinTheTransportsBound(t *testing.T) {
	const n = 8
	var mu sync.Mutex
	var seen []propSize
	fss := map[uint64]*heldFS{}
	c := newClusterOn(t, 22, assign.DefaultConfig, never, func(id uint64) wal.FS {
		fss[id] = &heldFS{FS: wal.OS{}}
		return fss[id]
	}, func(c *cluster) {
		c.noBatch, c.tick, c.checked = false, 100*time.Millisecond, true // the test sets the mode itself
		c.wrap = func(tr Transport) Transport { return propSizes{tr, &mu, &seen} }
	})
	lead := c.leader()
	var follower uint64
	for _, id := range c.running() {
		if id != lead {
			follower = id
			break
		}
	}
	c.propose(lead, update("first"))
	c.settle(1)
	// From here only the follower proposes, so every take reported is the follower's.
	largestTake := 0
	watchTakes(t, func(_ bool, taken int) { mu.Lock(); largestTake = max(largestTake, taken); mu.Unlock() })
	// The vehicle IDs are too long to be registered: each is refused once applied.
	big := func(i int) string { return fmt.Sprintf("v%d-%s", i, strings.Repeat("x", 2*maxSizePerMsg/5)) }
	_, _ = whileHeld(t, c.nodes[follower], fss[follower], updates(n, big))
	c.settle(n + 1)
	mu.Lock()
	defer mu.Unlock()
	forwarded, largest := 0, 0
	for _, m := range seen {
		if m.entries > 1 && m.data > maxSizePerMsg {
			t.Errorf("replica %d sent a proposal message of %d entries, %d bytes of data: over maxSizePerMsg (%d) with more than one entry",
				m.from, m.entries, m.data, maxSizePerMsg)
		}
		if m.encoded > MaxMessage {
			t.Errorf("replica %d sent a proposal message of %d bytes: over the transport's MaxMessage (%d)", m.from, m.encoded, MaxMessage)
		}
		if m.from == follower && m.entries > 1 {
			forwarded++
			largest = max(largest, m.entries)
		}
	}
	t.Logf("%d proposal messages sent; the follower forwarded %d of more than one entry, the largest of %d; its largest take held %d",
		len(seen), forwarded, largest, largestTake)
	if forwarded == 0 {
		t.Fatalf("the follower forwarded no proposal message of more than one entry: the test did not reach a take")
	}
	if largestTake < 3 {
		t.Fatalf("the follower's largest take held %d proposals: a take needs three to pass maxSizePerMsg, so the test did not reach the split", largestTake)
	}
}

// A proposal message Raft drops counts each of its proposals as one dropped proposal:
// the first is logged, and the others are counted in the next line, so that a batch of
// many shows as many. Here Raft is a follower with no leader, which drops every proposal.
func TestADroppedTakeCountsEachProposal(t *testing.T) {
	rn, err := raft.NewRawNode(&raft.Config{ID: 1, ElectionTick: 10, HeartbeatTick: 1, Storage: raft.NewMemoryStorage(),
		MaxSizePerMsg: maxSizePerMsg, MaxInflightMsgs: 256})
	if err != nil {
		t.Fatal(err)
	}
	if err := rn.Bootstrap([]raft.Peer{{ID: 1}, {ID: 2}}); err != nil {
		t.Fatal(err)
	}
	got := &logLines{}
	n := &Node{cfg: Config{ID: 1, Logf: got.logf}, rn: rn, waiting: map[uint64]*proposal{}}
	take := func(k int) {
		var ps []*proposal
		var ents []*pb.Entry
		for range k {
			ps = append(ps, &proposal{raw: []byte("entry"), result: make(chan proposalResult, 1)})
			ents = append(ents, &pb.Entry{Data: []byte("entry")})
		}
		n.step(ps, ents)
		for i, p := range ps {
			select {
			case r := <-p.result:
				if !errors.Is(r.err, ErrDropped) {
					t.Fatalf("proposal %d of a take of %d on a follower with no leader: %v, want ErrDropped", i, k, r.err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("proposal %d of a take of %d on a follower with no leader: not answered within 5 s", i, k)
			}
		}
	}
	take(5)
	if ls := got.matching(dropLine); len(ls) != 1 || strings.Contains(ls[0], "more since") {
		t.Fatalf("a dropped take of 5 gave the lines %q, want one line, for its first", ls)
	}
	n.drops.last = n.drops.last.Add(-2 * time.Second) // the next drop is logged
	take(1)
	ls := got.matching(dropLine)
	if len(ls) != 2 || !strings.HasSuffix(ls[1], "; 4 more since the last such line") {
		t.Fatalf("after a dropped take of 5 and one more, the lines are %q; the second must count the take's other 4", ls)
	}
}
