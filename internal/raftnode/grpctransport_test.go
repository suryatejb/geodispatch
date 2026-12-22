package raftnode

import (
	"net"
	"sync"
	"testing"
	"time"

	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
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
	r := &receiver{srv: grpc.NewServer(), addr: lis.Addr().String()}
	RegisterRaft(r.srv, id, func(m *pb.Message) { r.mu.Lock(); r.got = append(r.got, m); r.mu.Unlock() })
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
// for another replica is dropped by the receiver; after the receiver restarts on the
// same address, the sender reconnects and messages flow again.
func TestGRPCTransport(t *testing.T) {
	r2 := listen(t, 2, "")
	tr := NewGRPCTransport(map[uint64]string{2: r2.addr})
	defer tr.Close()

	msgs := []*pb.Message{heartbeat(2, 5), heartbeat(2, 6), heartbeat(3, 7)}
	tr.Send(msgs)
	msgs[0].Term = proto.Uint64(99) // Send copied it: a change afterwards does not travel
	waitFor(t, func() bool { return r2.count() == 2 })
	time.Sleep(50 * time.Millisecond)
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
}
