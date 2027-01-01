package raftnode

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"

	"github.com/suryatejb/geodispatch/internal/assign"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// logLines keeps the lines the replicas log, for a test to read.
type logLines struct {
	mu  sync.Mutex
	all []string
}

func (l *logLines) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = append(l.all, fmt.Sprintf(format, args...))
}

// matching returns the lines re matches.
func (l *logLines) matching(re *regexp.Regexp) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, s := range l.all {
		if re.MatchString(s) {
			out = append(out, s)
		}
	}
	return out
}

// slowSyncFS is the real file system whose file syncs take 5 ticks more while slow is
// set.
type slowSyncFS struct {
	wal.OS
	slow *atomic.Bool
}

type slowSyncFile struct {
	wal.File
	slow *atomic.Bool
}

func (f slowSyncFS) Create(name string) (wal.File, error) {
	file, err := f.OS.Create(name)
	return slowSyncFile{file, f.slow}, err
}

func (f slowSyncFS) OpenAppend(name string) (wal.File, error) {
	file, err := f.OS.OpenAppend(name)
	return slowSyncFile{file, f.slow}, err
}

func (f slowSyncFile) Sync() error {
	if f.slow.Load() {
		time.Sleep(5 * testTick)
	}
	return f.File.Sync()
}

var (
	// The two lines give the replica's tick, the test clusters' testTick.
	slowSyncLine = regexp.MustCompile(`^replica ([0-9]+): a log write and sync took [0-9.]+m?s \(the tick is ` + regexp.QuoteMeta(testTick.String()) + `\)`)
	lateTickLine = regexp.MustCompile(`^replica ([0-9]+): [0-9.]+m?s between two ticks \(the tick is ` + regexp.QuoteMeta(testTick.String()) + `\)`)
	dropLine     = regexp.MustCompile(`^replica ([0-9]+) dropped a proposal: raft proposal dropped \(as State[A-Za-z]+, leader 0, term ([0-9]+)\)`)
	dropMoreLine = regexp.MustCompile(`\); [0-9]+ more since the last such line$`)
	moreLine     = regexp.MustCompile(`; [0-9]+ more since the last such line, the longest [0-9.]+m?s$`)
)

// perReplica counts the lines by the replica each names.
func perReplica(ls []string, re *regexp.Regexp) map[string]int {
	n := map[string]int{}
	for _, s := range ls {
		n[re.FindStringSubmatch(s)[1]]++
	}
	return n
}

// While every log sync takes 5 ticks more, for 2.5 s of updates, each replica logs its
// slow log writes and the ticks that came late, each at most once a second, and a later
// line says how many it left out.
func TestSlowSyncsAndLateTicksAreLogged(t *testing.T) {
	var slow atomic.Bool
	got := &logLines{}
	c := newClusterOn(t, 25, assign.DefaultConfig, never, func(uint64) wal.FS { return slowSyncFS{wal.OS{}, &slow} },
		func(c *cluster) { c.logf = got.logf })
	c.leader()
	slow.Store(true)
	start := time.Now()
	for i := 0; time.Since(start) < 2500*time.Millisecond; i++ {
		c.proposeRetrying(update(fmt.Sprint("v", i)))
	}
	slow.Store(false)
	took := time.Since(start)
	for _, k := range []struct {
		name string
		re   *regexp.Regexp
	}{{"slow log writes", slowSyncLine}, {"late ticks", lateTickLine}} {
		ls := got.matching(k.re)
		if len(ls) == 0 {
			t.Fatalf("no line about %s in %v of syncs %v slower", k.name, took.Round(time.Millisecond), 5*testTick)
		}
		// At most one a second for each replica: the first, then one per second after it.
		most := int(took/time.Second) + 2
		for id, n := range perReplica(ls, k.re) {
			if n > most {
				t.Errorf("replica %s logged %d lines about %s in %v: more than one a second", id, n, k.name, took.Round(time.Millisecond))
			}
		}
		more := 0
		for _, s := range ls {
			if moreLine.MatchString(s) {
				more++
			}
		}
		if more == 0 {
			t.Errorf("no line about %s says how many it left out: %q", k.name, ls)
		}
	}
}

// A proposal Raft drops, here on a replica left with no leader, is logged with the
// replica's state, and twenty dropped at once give one line.
func TestADroppedProposalIsLogged(t *testing.T) {
	got := &logLines{}
	c := newClusterOn(t, 26, assign.DefaultConfig, never, func(uint64) wal.FS { return wal.OS{} },
		func(c *cluster) { c.logf = got.logf })
	lead := c.leader()
	for _, id := range c.ids {
		if id != lead {
			c.stop(id)
		}
	}
	// CheckQuorum: the leader steps down once it has heard from no follower for an
	// election timeout.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(testTick) {
		if s, _ := c.nodes[lead].Status(); s.Lead == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the leader, alone, did not step down within 10 s")
		}
	}
	for i := range 20 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := c.nodes[lead].Propose(ctx, update(fmt.Sprint("v", i)))
		cancel()
		if !errors.Is(err, ErrDropped) {
			t.Fatalf("proposal %d on a replica with no leader: %v, want ErrDropped", i, err)
		}
	}
	ls := got.matching(dropLine)
	if len(ls) == 0 {
		t.Fatalf("no line about the dropped proposals; the replicas logged %q", got.matching(regexp.MustCompile("")))
	}
	if len(ls) > 2 {
		t.Errorf("%d lines about 20 proposals dropped at once: %q", len(ls), ls)
	}
	// The line gives the replica's term (alone, it can't start a new one: PreVote).
	s, ok := c.nodes[lead].Status()
	if !ok {
		t.Fatal("the replica stopped")
	}
	if term := dropLine.FindStringSubmatch(ls[0])[2]; term != fmt.Sprint(s.Term) {
		t.Errorf("the line gives term %s, the replica is at term %d: %q", term, s.Term, ls[0])
	}
	// A drop logged, one right after it left out, and a second later one more: its line
	// says how many were left out, and nothing about how long they took.
	for i, pause := range []time.Duration{1100 * time.Millisecond, 0, 1100 * time.Millisecond} {
		time.Sleep(pause)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := c.nodes[lead].Propose(ctx, update(fmt.Sprint("late", i)))
		cancel()
		if !errors.Is(err, ErrDropped) {
			t.Fatalf("late proposal %d: %v, want ErrDropped", i, err)
		}
	}
	ls = got.matching(dropLine)
	if last := ls[len(ls)-1]; !dropMoreLine.MatchString(last) {
		t.Errorf("the last line doesn't say how many were left out, or says how long: %q", last)
	}
}

// A replica whose loop is stuck, here in a log sync that takes 2 s, does not answer
// StatusWithin in time, and the messages it has no room for are counted as dropped.
func TestAStuckLoopIsReported(t *testing.T) {
	var slow atomic.Bool
	c := newClusterOn(t, 27, assign.DefaultConfig, never, func(uint64) wal.FS { return stuckSyncFS{wal.OS{}, &slow} })
	lead := c.leader()
	if _, ok := c.nodes[lead].StatusWithin(time.Second); !ok {
		t.Fatal("a running replica did not answer within 1 s")
	}
	if waiting, dropped := c.nodes[lead].Inbox(); dropped != 0 {
		t.Fatalf("a running replica's inbox: %d waiting, %d dropped", waiting, dropped)
	}
	slow.Store(true)
	go func() { _, _ = c.nodes[lead].Propose(context.Background(), update("stuck")) }()
	// The proposal's sync holds the loop for 2 s: the status read gives up, and a burst
	// of messages overflows the inbox (4,096).
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	if _, ok := c.nodes[lead].StatusWithin(200 * time.Millisecond); ok {
		t.Fatal("a replica stuck in a sync answered")
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("StatusWithin(200 ms) took %v", took)
	}
	for i := range 5000 {
		c.nodes[lead].Step(&pb.Message{Type: pb.MessageType_MsgHeartbeatResp.Enum(), From: proto.Uint64(follower(c, lead)), To: proto.Uint64(lead), Term: proto.Uint64(uint64(i))})
	}
	if waiting, dropped := c.nodes[lead].Inbox(); dropped < 5000-4096 || waiting > 4096 {
		t.Fatalf("after 5,000 messages to a stuck replica: %d waiting, %d dropped", waiting, dropped)
	}
	slow.Store(false)
}

// stuckSyncFS makes each sync take 2 s while slow is set.
type stuckSyncFS struct {
	wal.OS
	slow *atomic.Bool
}

func (f stuckSyncFS) Create(name string) (wal.File, error) {
	file, err := f.OS.Create(name)
	return stuckSyncFile{file, f.slow}, err
}

func (f stuckSyncFS) OpenAppend(name string) (wal.File, error) {
	file, err := f.OS.OpenAppend(name)
	return stuckSyncFile{file, f.slow}, err
}

type stuckSyncFile struct {
	wal.File
	slow *atomic.Bool
}

func (f stuckSyncFile) Sync() error {
	if f.slow.Load() {
		time.Sleep(2 * time.Second)
	}
	return f.File.Sync()
}
