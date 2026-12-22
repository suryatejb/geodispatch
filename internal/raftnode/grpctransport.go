package raftnode

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

// The replicas of a group send each other Raft's messages over one gRPC stream per
// pair, from sender to receiver. The service is internal to a group, not part of the
// public API in api/, so it is declared here by hand, with etcd Raft's own message type.
const (
	raftService = "geodispatch.raftnode.v1.Raft"
	raftSend    = "/" + raftService + "/Send"
)

var raftServiceDesc = grpc.ServiceDesc{
	ServiceName: raftService,
	HandlerType: (*any)(nil),
	Streams: []grpc.StreamDesc{{
		StreamName:    "Send",
		ClientStreams: true,
		Handler: func(srv any, stream grpc.ServerStream) error {
			return srv.(*raftServer).receive(stream)
		},
	}},
	Metadata: "internal/raftnode/grpctransport.go",
}

type raftServer struct {
	self uint64
	step func(*pb.Message)
}

func (s *raftServer) receive(stream grpc.ServerStream) error {
	for {
		m := new(pb.Message)
		err := stream.RecvMsg(m)
		if errors.Is(err, io.EOF) {
			return stream.SendMsg(&emptypb.Empty{})
		}
		if err != nil {
			return err
		}
		if m.GetTo() != s.self {
			continue // for another replica: a misrouted message is dropped
		}
		s.step(m)
	}
}

// RegisterRaft serves Raft's messages for replica self on s, handing each to step
// (Node.Step, which never blocks).
func RegisterRaft(s *grpc.Server, self uint64, step func(*pb.Message)) {
	s.RegisterService(&raftServiceDesc, &raftServer{self: self, step: step})
}

// GRPCTransport sends Raft's messages to the other replicas over gRPC. Each peer has a
// queue and a goroutine that keeps a stream open, reconnecting after a failure. Send
// never blocks: a message whose peer's queue is full is dropped, as a lost message.
type GRPCTransport struct {
	peers map[uint64]*peer
	wg    sync.WaitGroup
	stop  context.CancelFunc
}

type peer struct {
	addr string
	ch   chan *pb.Message
}

// NewGRPCTransport starts the senders to the given peers (ID to address), which must
// not include this replica. Close stops them.
func NewGRPCTransport(peers map[uint64]string) *GRPCTransport {
	ctx, cancel := context.WithCancel(context.Background())
	t := &GRPCTransport{peers: map[uint64]*peer{}, stop: cancel}
	for id, addr := range peers {
		p := &peer{addr: addr, ch: make(chan *pb.Message, 1024)}
		t.peers[id] = p
		t.wg.Add(1)
		go func() {
			defer t.wg.Done()
			p.run(ctx)
		}()
	}
	return t
}

// Send queues a copy of each message for its peer: the message is encoded later, on
// the peer's goroutine, after Raft may have moved on.
func (t *GRPCTransport) Send(msgs []*pb.Message) {
	for _, m := range msgs {
		p := t.peers[m.GetTo()]
		if p == nil {
			continue
		}
		select {
		case p.ch <- proto.Clone(m).(*pb.Message):
		default:
		}
	}
}

// Close stops the senders and waits for them.
func (t *GRPCTransport) Close() {
	t.stop()
	t.wg.Wait()
}

// run keeps a stream to the peer and sends what is queued. After a failure it waits a
// little and connects again; messages queued meanwhile wait, up to the queue's size.
func (p *peer) run(ctx context.Context) {
	conn, err := grpc.NewClient(p.addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return // a bad address: nothing will ever reach this peer
	}
	defer func() { _ = conn.Close() }()
	for ctx.Err() == nil {
		p.stream(ctx, conn)
		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (p *peer) stream(ctx context.Context, conn *grpc.ClientConn) {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s, err := conn.NewStream(sctx, &raftServiceDesc.Streams[0], raftSend)
	if err != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-p.ch:
			if err := s.SendMsg(m); err != nil {
				return // the message is lost with the stream; Raft sends again
			}
		}
	}
}
