package raftnode

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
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

// MaxMessage is the largest Raft message the transport carries. Raft puts in one
// message the entries up to maxSizePerMsg, and always at least one: so its entries hold
// at most one entry of the log's largest size, or maxSizePerMsg, whichever is more; the
// rest is room for the entries' and the message's own fields. A server that receives
// Raft's messages must accept messages this large (grpc.MaxRecvMsgSize).
const MaxMessage = max(wal.MaxEntryData, maxSizePerMsg) + 1<<20

// NewRaftServer returns a gRPC server for Raft's messages to replica self, handing
// each to step (Node.Step, which never blocks). It accepts messages up to MaxMessage
// (gRPC's default limit, 4 MiB, would refuse a large entry at every try), and sends
// keepalives, so that a stream from a peer that vanished without closing it ends.
func NewRaftServer(self uint64, step func(*pb.Message)) *grpc.Server {
	s := grpc.NewServer(grpc.MaxRecvMsgSize(MaxMessage),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: 10 * time.Second, Timeout: 5 * time.Second}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 5 * time.Second, PermitWithoutStream: true}))
	s.RegisterService(&raftServiceDesc, &raftServer{self: self, step: step})
	return s
}

// GRPCTransport sends Raft's messages to the other replicas over gRPC. Each peer has a
// queue and a goroutine that keeps a stream open, opening a new one 50 ms after a
// failure (the connection under it is retried at most a second apart). Send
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
	// A peer that is down is tried again at most a second apart (gRPC's default backoff
	// grows to two minutes), and keepalives find one that vanished without closing the
	// connection, instead of writing into it for the minutes TCP takes to give up.
	conn, err := grpc.NewClient(p.addr, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithConnectParams(grpc.ConnectParams{Backoff: backoff.Config{BaseDelay: 50 * time.Millisecond,
			Multiplier: 1.6, Jitter: 0.2, MaxDelay: time.Second}, MinConnectTimeout: time.Second}),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 10 * time.Second, Timeout: 5 * time.Second, PermitWithoutStream: true}),
		grpc.WithDefaultCallOptions(grpc.MaxCallSendMsgSize(MaxMessage)))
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
