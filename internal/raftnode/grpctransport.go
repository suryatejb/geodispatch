package raftnode

import (
	"context"
	"errors"
	"io"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/protobuf/proto"

	raftnodev1 "github.com/suryatejb/geodispatch/internal/raftnode/proto/geodispatch/raftnode/v1"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// The replicas of a group send each other Raft's messages over one gRPC stream per
// pair, from sender to receiver. The service is internal to a group, not part of the
// public API in api/. It is declared in internal/raftnode/proto, with etcd Raft's own
// message type, and checked by buf like the API.

type raftServer struct {
	raftnodev1.UnimplementedRaftServiceServer
	self uint64
	step func(*pb.Message)
}

// Send steps each message addressed to this replica, and drops any other.
func (s *raftServer) Send(stream grpc.ClientStreamingServer[raftnodev1.SendRequest, raftnodev1.SendResponse]) error {
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return stream.SendAndClose(&raftnodev1.SendResponse{})
		}
		if err != nil {
			return err
		}
		m := req.GetMessage()
		if m == nil || m.GetTo() != s.self {
			continue // empty, or for another replica: a misrouted message is dropped
		}
		s.step(m)
	}
}

// MaxMessage is the largest request the transport carries: one Raft message in its
// SendRequest. Raft puts in one
// message the entries up to maxSizePerMsg, and always at least one: so its entries hold
// at most one entry of the log's largest size, or maxSizePerMsg, whichever is more; the
// rest is room for the entries' and the message's own fields, and for the few bytes
// (a tag and a length, at most 11) of the SendRequest that wraps each message on the
// wire (transport.proto). A server that receives Raft's messages must accept messages
// this large (grpc.MaxRecvMsgSize).
const MaxMessage = max(wal.MaxEntryData, maxSizePerMsg) + 1<<20

// NewRaftServer returns a gRPC server for Raft's messages to replica self, handing
// each to step (Node.Step, which never blocks). It accepts messages up to MaxMessage
// (gRPC's default limit, 4 MiB, would refuse a large entry at every try), and sends
// keepalives, so that a stream from a peer that vanished without closing it ends.
func NewRaftServer(self uint64, step func(*pb.Message)) *grpc.Server {
	s := grpc.NewServer(grpc.MaxRecvMsgSize(MaxMessage),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: 10 * time.Second, Timeout: 5 * time.Second}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 5 * time.Second, PermitWithoutStream: true}))
	raftnodev1.RegisterRaftServiceServer(s, &raftServer{self: self, step: step})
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
	id   uint64
	addr string
	ch   chan *pb.Message
	// For PeerState: the connection once made, and counts kept as the peer's goroutine
	// and Send go.
	conn               atomic.Pointer[grpc.ClientConn]
	lost, sent, broken atomic.Int64
}

// PeerState is what the transport knows of its link to one peer. It is for diagnostics:
// telling a link that carries nothing from a peer that is down.
type PeerState struct {
	ID uint64
	// Conn is the gRPC connection's state: IDLE, CONNECTING, READY, TRANSIENT_FAILURE or
	// SHUTDOWN; "none" before the connection exists.
	Conn   string
	Queued int   // messages waiting to be sent
	Lost   int64 // messages dropped so far because the queue was full
	Sent   int64 // messages written to a stream so far
	Broken int64 // streams that failed to open or ended with an error, so far
}

// Peers reports each peer's link, in order of ID.
func (t *GRPCTransport) Peers() []PeerState {
	out := make([]PeerState, 0, len(t.peers))
	for _, p := range t.peers {
		s := PeerState{ID: p.id, Conn: "none", Queued: len(p.ch), Lost: p.lost.Load(), Sent: p.sent.Load(), Broken: p.broken.Load()}
		if c := p.conn.Load(); c != nil {
			s.Conn = c.GetState().String()
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// NewGRPCTransport starts the senders to the given peers (ID to address), which must
// not include this replica. Close stops them.
func NewGRPCTransport(peers map[uint64]string) *GRPCTransport {
	ctx, cancel := context.WithCancel(context.Background())
	t := &GRPCTransport{peers: map[uint64]*peer{}, stop: cancel}
	for id, addr := range peers {
		p := &peer{id: id, addr: addr, ch: make(chan *pb.Message, 1024)}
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
			p.lost.Add(1)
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
	p.conn.Store(conn)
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
	s, err := raftnodev1.NewRaftServiceClient(conn).Send(sctx)
	if err != nil {
		p.broken.Add(1)
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-p.ch:
			if err := s.Send(&raftnodev1.SendRequest{Message: m}); err != nil {
				p.broken.Add(1)
				return // the message is lost with the stream; Raft sends again
			}
			p.sent.Add(1)
		}
	}
}
