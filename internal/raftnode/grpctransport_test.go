package raftnode

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"

	raftnodev1 "github.com/suryatejb/geodispatch/internal/raftnode/proto/geodispatch/raftnode/v1"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// receiver serves replica id's end of the transport on 127.0.0.1, and records what
// reaches it.
type receiver struct {
	mu   sync.Mutex
	got  []*pb.Message
	srv  *grpc.Server
	addr string
}

func listen(t *testing.T, id uint64, addr string) *receiver {
	t.Helper()
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	var lis net.Listener
	var err error
	for range 50 { // a port just freed may take a moment to be free again
		if lis, err = net.Listen("tcp", addr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	r := &receiver{addr: lis.Addr().String()}
	r.srv = NewRaftServer(id, func(m *pb.Message) { r.mu.Lock(); r.got = append(r.got, m); r.mu.Unlock() })
	go func() { _ = r.srv.Serve(lis) }()
	t.Cleanup(r.srv.Stop)
	return r
}

func (r *receiver) count() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.got) }

// heartbeat is a heartbeat from replica 1.
func heartbeat(to, term uint64) *pb.Message {
	return &pb.Message{Type: pb.MessageType_MsgHeartbeat.Enum(), From: proto.Uint64(1), To: proto.Uint64(to), Term: proto.Uint64(term)}
}

// Messages reach the replica they are for, as sent and in order on one link; a message
// for another replica that reaches this one (here, replica 3 is given replica 2's
// address by mistake) is dropped by the receiver; after the receiver restarts on the
// same address, the sender reconnects and messages flow again.
func TestGRPCTransport(t *testing.T) {
	r2 := listen(t, 2, "")
	tr := NewGRPCTransport(map[uint64]string{2: r2.addr, 3: r2.addr})
	defer tr.Close()

	msgs := []*pb.Message{heartbeat(2, 5), heartbeat(3, 7), heartbeat(2, 6)}
	tr.Send(msgs)
	msgs[0].Term = proto.Uint64(99) // Send copied it: a change afterwards does not travel
	waitFor(t, func() bool { return r2.count() >= 2 })
	// The messages for replica 3 go on a stream of their own; 200 ms gives them time to
	// arrive, if the receiver let them through.
	time.Sleep(200 * time.Millisecond)
	r2.mu.Lock()
	got := r2.got
	r2.mu.Unlock()
	if len(got) != 2 || got[0].GetTerm() != 5 || got[1].GetTerm() != 6 {
		t.Fatalf("received %v; want the two heartbeats for replica 2, terms 5 then 6", got)
	}

	r2.srv.Stop()
	tr.Send([]*pb.Message{heartbeat(2, 8)}) // lost with the receiver, or sent once it is back
	r2b := listen(t, 2, r2.addr)
	waitFor(t, func() bool {
		tr.Send([]*pb.Message{heartbeat(2, 9)})
		time.Sleep(20 * time.Millisecond)
		return r2b.count() > 0
	})
}

// A client of the generated service, as a faulty peer might be: a request
// without a message and one with a message for another replica are dropped, the others
// stepped in order, and the stream ends with an empty response.
func TestRaftServiceDropsWhatIsNotForIt(t *testing.T) {
	r3 := listen(t, 3, "")
	conn, err := grpc.NewClient(r3.addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stream, err := raftnodev1.NewRaftServiceClient(conn).Send(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []*raftnodev1.SendRequest{{}, {Message: heartbeat(2, 4)}, {Message: heartbeat(3, 5)}, {}, {Message: heartbeat(3, 6)}} {
		if err := stream.Send(req); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := stream.CloseAndRecv(); err != nil {
		t.Fatalf("the stream ended with %v", err)
	}
	r3.mu.Lock()
	got := r3.got
	r3.mu.Unlock()
	if len(got) != 2 || got[0].GetTerm() != 5 || got[1].GetTerm() != 6 {
		t.Fatalf("stepped %v; want the two heartbeats for replica 3, terms 5 then 6", got)
	}
}

// Send never blocks: with the peer unreachable, a burst larger than the queue returns
// at once, the excess dropped.
func TestGRPCTransportSendNeverBlocks(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	_ = lis.Close() // nothing listens there now
	tr := NewGRPCTransport(map[uint64]string{2: addr})
	defer tr.Close()
	burst := make([]*pb.Message, 5000)
	for i := range burst {
		burst[i] = heartbeat(2, uint64(i))
	}
	done := make(chan struct{})
	go func() { tr.Send(burst); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("Send of %d messages to an unreachable peer still blocks after 2 s", len(burst))
	}
	// What does not fit in the queue (1,024) is counted as lost, and the link says it is
	// not up.
	if p := tr.Peers()[0]; p.Lost < int64(len(burst)-1024) || p.Queued > 1024 || p.Sent != 0 || p.Conn == "READY" {
		t.Fatalf("after %d messages to an unreachable peer: %+v", len(burst), p)
	}
	waitFor(t, func() bool { return tr.Peers()[0].Broken > 0 })
}

// The transport reports each link: up and carrying what was sent, then broken once the
// peer is gone.
func TestGRPCTransportReportsItsLinks(t *testing.T) {
	r2 := listen(t, 2, "")
	tr := NewGRPCTransport(map[uint64]string{2: r2.addr})
	defer tr.Close()
	if ps := tr.Peers(); len(ps) != 1 || ps[0].ID != 2 {
		t.Fatalf("peers %+v, want replica 2 alone", ps)
	}
	tr.Send([]*pb.Message{heartbeat(2, 1), heartbeat(2, 2), heartbeat(2, 3)})
	waitFor(t, func() bool { return r2.count() == 3 })
	waitFor(t, func() bool { p := tr.Peers()[0]; return p.Sent == 3 && p.Conn == "READY" })
	if p := tr.Peers()[0]; p.Queued != 0 || p.Lost != 0 || p.Broken != 0 {
		t.Fatalf("a link that carried 3 messages: %+v", p)
	}
	r2.srv.Stop()
	waitFor(t, func() bool {
		tr.Send([]*pb.Message{heartbeat(2, 4)})
		time.Sleep(20 * time.Millisecond)
		return tr.Peers()[0].Broken > 0
	})
}

// largestBound is how long the largest entry may take to arrive.
const largestBound = 10 * time.Second

// A message carrying an entry of the log's largest size gets through, once, within
// largestBound: gRPC's default limit of 4 MiB would refuse it at every try. So that a
// failure says whether the message came late or not at all, the test keeps waiting up
// to a minute after the bound, and fails either way, saying which, with the time it
// arrived; a run that passes logs it (seen with -v). The time runs from just before
// Send, so the copy Send makes counts against the bound. The test then waits as long
// again, and a second more: a second copy arriving by then fails it too.
func TestGRPCTransportCarriesTheLargestEntry(t *testing.T) {
	r2 := listen(t, 2, "")
	tr := NewGRPCTransport(map[uint64]string{2: r2.addr})
	defer tr.Close()
	app := &pb.Message{Type: pb.MessageType_MsgApp.Enum(), From: proto.Uint64(1), To: proto.Uint64(2), Term: proto.Uint64(1),
		Entries: []*pb.Entry{{Index: proto.Uint64(1), Term: proto.Uint64(1), Type: pb.EntryType_EntryNormal.Enum(), Data: make([]byte, wal.MaxEntryData)}}}
	start := time.Now()
	tr.Send([]*pb.Message{app})
	var took time.Duration
	for giveUp := start.Add(largestBound + time.Minute); took == 0; time.Sleep(testTick) {
		switch {
		case r2.count() >= 1:
			took = time.Since(start)
		case time.Now().After(giveUp):
			t.Fatalf("the largest entry never arrived: not within %v, %v past the %v bound", time.Since(start).Round(time.Millisecond), time.Minute, largestBound)
		}
	}
	if took > largestBound {
		t.Fatalf("the largest entry arrived late: after %v, over the %v bound", took.Round(time.Millisecond), largestBound)
	}
	t.Logf("the largest entry (%d bytes of data) arrived after %v", wal.MaxEntryData, took.Round(time.Millisecond))
	time.Sleep(took + time.Second)
	if n := r2.count(); n != 1 {
		t.Fatalf("the largest entry arrived %d times, want once", n)
	}
	r2.mu.Lock()
	defer r2.mu.Unlock()
	if got := len(r2.got[0].GetEntries()[0].GetData()); got != wal.MaxEntryData {
		t.Fatalf("an entry of %d bytes arrived with %d", wal.MaxEntryData, got)
	}
}
