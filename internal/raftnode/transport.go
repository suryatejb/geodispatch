package raftnode

import (
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

// MemNet delivers Raft's messages between replicas in one process. A message to a
// replica that is not joined is dropped.
type MemNet struct {
	mu    sync.Mutex
	nodes map[uint64]*Node
}

// NewMemNet returns an empty network.
func NewMemNet() *MemNet { return &MemNet{nodes: map[uint64]*Node{}} }

// Join connects a replica, replacing one with the same ID (a restarted replica).
func (m *MemNet) Join(id uint64, n *Node) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nodes[id] = n
}

// Leave disconnects a replica.
func (m *MemNet) Leave(id uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.nodes, id)
}

// Send delivers each message to the replica it is for. Each gets its own copy, as it
// would over a network.
func (m *MemNet) Send(msgs []*pb.Message) {
	for _, msg := range msgs {
		m.mu.Lock()
		n := m.nodes[msg.GetTo()]
		m.mu.Unlock()
		if n != nil {
			n.Step(proto.Clone(msg).(*pb.Message))
		}
	}
}

// Faults is a Transport that loses, delays and cuts off messages before handing them
// to the next Transport. One Faults may be shared by every replica of a network: its
// rules are by message, from one replica to another.
type Faults struct {
	Next Transport

	mu       sync.Mutex
	rng      *rand.Rand
	drop     float64
	min, max time.Duration
	cut      map[[2]uint64]bool
	timers   sync.WaitGroup
}

// NewFaults returns a Faults that hands every message on, until told otherwise, with
// its random choices drawn from seed.
func NewFaults(next Transport, seed uint64) *Faults {
	// A seeded source, so a test can draw the same faults again; nothing secret is drawn.
	return &Faults{Next: next, rng: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)), cut: map[[2]uint64]bool{}} //nolint:gosec // see above
}

// Drop loses each message with probability p.
func (f *Faults) Drop(p float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drop = p
}

// Delay holds each message for a time drawn evenly from [lo, hi]. Messages delayed by
// different times arrive out of order.
func (f *Faults) Delay(lo, hi time.Duration) {
	if lo < 0 || hi < lo {
		panic(fmt.Sprintf("raftnode: Delay(%v, %v): want 0 <= lo <= hi", lo, hi))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.min, f.max = lo, hi
}

// Cut cuts the link from one replica to another, one way only.
func (f *Faults) Cut(from, to uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cut[[2]uint64{from, to}] = true
}

// Partition cuts every link between replicas in different groups, both ways; links
// within a group, and those of replicas in no group, are left as they are.
func (f *Faults) Partition(groups ...[]uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, a := range groups {
		for j, b := range groups {
			if i == j {
				continue
			}
			for _, x := range a {
				for _, y := range b {
					f.cut[[2]uint64{x, y}] = true
				}
			}
		}
	}
}

// Isolate cuts every link to and from one replica.
func (f *Faults) Isolate(id uint64, all []uint64) {
	var rest []uint64
	for _, x := range all {
		if x != id {
			rest = append(rest, x)
		}
	}
	f.Partition([]uint64{id}, rest)
}

// Heal restores every link, and stops losing and delaying messages.
func (f *Faults) Heal() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cut, f.drop, f.min, f.max = map[[2]uint64]bool{}, 0, 0, 0
}

// Wait waits for the delayed messages to be handed on.
func (f *Faults) Wait() { f.timers.Wait() }

// Send applies the rules to each message.
func (f *Faults) Send(msgs []*pb.Message) {
	var now []*pb.Message
	for _, m := range msgs {
		f.mu.Lock()
		lost := f.cut[[2]uint64{m.GetFrom(), m.GetTo()}] || (f.drop > 0 && f.rng.Float64() < f.drop)
		var d time.Duration
		if !lost && f.max > 0 {
			d = f.min + time.Duration(f.rng.Int64N(int64(f.max-f.min)+1))
		}
		f.mu.Unlock()
		switch {
		case lost:
		case d == 0:
			now = append(now, m)
		default:
			f.timers.Add(1)
			time.AfterFunc(d, func() {
				defer f.timers.Done()
				f.Next.Send([]*pb.Message{m})
			})
		}
	}
	if len(now) > 0 {
		f.Next.Send(now)
	}
}
