// Command assignd runs one replica of an assignment shard: the state machine of
// internal/assign, replicated with Raft over gRPC, on the replica's write-ahead log.
// Clients call AssignmentService on -listen; the replicas send each other Raft's
// messages on the addresses in -peers.
//
// -listen defaults to 127.0.0.1; -peers has no default. Every address must be a loopback
// address (127.x.x.x or ::1, written as an IP, not a name): the replicas don't use
// TLS yet, so they must not listen or connect beyond the machine. TLS comes before any
// deployment where the replicas don't share one network namespace (kind, EKS, two
// hosts). A replica is started with -new only the first
// time, when the group is created; after that it restarts from its log, and a lost log
// refuses the start (a lost replica is replaced, not restarted empty).
//
// If the log fails in a way that leaves the disk's state unknown (wal.ErrUnsafe), the
// replica writes a marker and exits with status 3 (bootmark.ExitStatus), a status
// nothing else in it uses; it then refuses to start again until the machine restarts
// (package bootmark).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/grpc"

	geov1 "github.com/suryatejb/geodispatch/api/geodispatch/v1"
	"github.com/suryatejb/geodispatch/internal/assign"
	"github.com/suryatejb/geodispatch/internal/raftnode"
	"github.com/suryatejb/geodispatch/internal/raftnode/bootmark"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

type options struct {
	id                uint64
	peers             string
	listen            string
	data, tmpfs       string
	isNew, batch      bool
	tick, expireEvery time.Duration
	electionTicks     int
	snapshotEvery     uint64
	keepEntries       uint64
	raftLog           bool
	metrics           string
}

func defineFlags(fs *flag.FlagSet) *options {
	o := &options{}
	fs.Uint64Var(&o.id, "id", 0, "this replica's ID, one of -peers")
	fs.StringVar(&o.peers, "peers", "", "every replica of the group as id=host:port, comma-separated: the addresses Raft's messages go to; each a loopback IP (127.x.x.x or ::1) until TLS is built")
	fs.StringVar(&o.listen, "listen", "127.0.0.1:50061", "gRPC address of AssignmentService; a loopback IP (127.x.x.x or ::1) until TLS is built")
	fs.StringVar(&o.data, "data", "", "the replica's data directory: the log in wal/, the state in state/; on a local disk, with wal/ not the root of a volume")
	fs.StringVar(&o.tmpfs, "tmpfs-dir", "/dev/shm/geodispatch", "a directory on a tmpfs, for the marker that outlives the process but not the machine")
	fs.BoolVar(&o.isNew, "new", false, "create the group: only at the replica's first start")
	fs.DurationVar(&o.tick, "tick", 100*time.Millisecond, "Raft's tick: the leader's heartbeat")
	fs.IntVar(&o.electionTicks, "election-ticks", raftnode.DefaultElectionTicks, "Raft's election timeout in ticks: a follower that hears no leader for this many ticks to twice as many less one starts an election; 2 to 100 (a failover waits for it)")
	fs.DurationVar(&o.expireEvery, "expire-every", time.Second, "how often the leader ends leases that were not renewed")
	fs.BoolVar(&o.batch, "batch", true, "propose the writes waiting together in one Raft Ready, sharing one log write and sync; false: one Ready for each")
	fs.Uint64Var(&o.snapshotEvery, "snapshot-every", 0, "Raft entries applied between snapshots of the state machine (0: 10,000)")
	fs.Uint64Var(&o.keepEntries, "keep-entries", 0, "entries before a snapshot kept in memory for a follower a little behind (0: 5,000)")
	fs.BoolVar(&o.raftLog, "raft-log", false, "write etcd Raft's own log to standard error (elections, votes, and why a proposal was dropped), and a line a second on the replica's state and its links to the others")
	fs.StringVar(&o.metrics, "metrics", "", "HTTP address for /metrics: call, commit and snapshot times, the Raft term and leadership, and how the replica was started; a loopback IP until TLS is built; empty: none")
	return o
}

func main() {
	o := defineFlags(flag.CommandLine)
	// A bad flag exits with 1 like any other refusal.
	flag.CommandLine.Init(os.Args[0], flag.ContinueOnError)
	if err := flag.CommandLine.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, *o))
}

// parsePeers reads id=host:port,...
func parsePeers(s string) (map[uint64]string, error) {
	peers := map[uint64]string{}
	for _, p := range strings.Split(s, ",") {
		k, addr, ok := strings.Cut(strings.TrimSpace(p), "=")
		id, err := strconv.ParseUint(k, 10, 64)
		if !ok || err != nil || id == 0 || !hostPort(addr) {
			return nil, fmt.Errorf("-peers: %q is not id=host:port", p)
		}
		if _, dup := peers[id]; dup {
			return nil, fmt.Errorf("-peers: replica %d is given twice", id)
		}
		peers[id] = addr
	}
	return peers, nil
}

// hostPort reports whether addr is host:port with a host and a port number. An empty
// host would listen on every interface without saying so; one that means to (the unspecified address)
// must say it.
func hostPort(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" || strings.ContainsAny(host, " \t") {
		return false
	}
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n > 0
}

// loopbackOnly refuses any address, -listen's or one of -peers', that is not a loopback
// IP. Without TLS, a replica's API and Raft's messages are open to anyone who can reach
// the address, and Raft trusts every message it gets: so, until TLS is built, nothing
// may listen or connect beyond the machine. A name is refused even if it is
// "localhost", since a name can resolve to any address.
func loopbackOnly(listen string, peers map[uint64]string) error {
	check := loopback
	if err := check("-listen", listen); err != nil {
		return err
	}
	ids := make([]uint64, 0, len(peers))
	for id := range peers {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		if err := check(fmt.Sprintf("-peers: replica %d's address", id), peers[id]); err != nil {
			return err
		}
	}
	return nil
}

// loopback refuses addr, named what in the error, unless it is a loopback IP.
func loopback(what, addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%s %q is not a loopback address (127.x.x.x or ::1, written as an IP): without TLS, which is not built yet, a replica must not listen or connect beyond this machine", what, addr)
	}
	return nil
}

// run returns the exit status: 0 after a signal, bootmark.ExitStatus (3) after
// wal.ErrUnsafe (the marker written), 1 for anything else. (Go's runtime exits with 2
// after a panic.)
func run(ctx context.Context, o options) int {
	logf := log.New(os.Stderr, fmt.Sprintf("assignd %d: ", o.id), log.LstdFlags|log.Lmicroseconds).Printf
	peers, err := parsePeers(o.peers)
	if err != nil {
		logf("%v", err)
		return 1
	}
	if !hostPort(o.listen) {
		logf("-listen %q is not host:port", o.listen)
		return 1
	}
	if _, ok := peers[o.id]; !ok {
		logf("-id %d is not one of -peers", o.id)
		return 1
	}
	if err := loopbackOnly(o.listen, peers); err != nil {
		logf("%v", err)
		return 1
	}
	// The metrics say how busy the replica is and how fast its disk is: loopback only too
	// (which also refuses an address with no host).
	if o.metrics != "" {
		if err := loopback("-metrics", o.metrics); err != nil {
			logf("%v", err)
			return 1
		}
	}
	if !filepath.IsAbs(o.data) {
		logf("-data must be an absolute path")
		return 1
	}
	logDir, stateDir := filepath.Join(o.data, "wal"), filepath.Join(o.data, "state")
	if err := checkDataDirs(logDir, stateDir); err != nil {
		logf("%v", err)
		return 1
	}

	// The marker is checked before the log is opened, and its lock is kept until exit.
	bootID, err := bootmark.BootID()
	if err != nil {
		logf("%v", err)
		return 1
	}
	// The marker's Check refuses a tmpfs directory that is relative or not on a tmpfs;
	// a relative one is refused here already, before anything is made for it.
	if !filepath.IsAbs(o.tmpfs) {
		logf("-tmpfs-dir must be an absolute path")
		return 1
	}
	if err := os.MkdirAll(o.tmpfs, 0o700); err != nil {
		logf("%v", err)
		return 1
	}
	marker := bootmark.Marker{FS: bootmark.OS{}, ID: fmt.Sprintf("assign-%d", o.id), StateDir: stateDir, TmpfsDir: o.tmpfs}
	lock, err := marker.Check(bootID)
	if err != nil {
		logf("%v", err)
		return 1
	}
	defer func() { _ = lock.Close() }()

	others := map[uint64]string{}
	ids := make([]uint64, 0, len(peers))
	for id, addr := range peers {
		ids = append(ids, id)
		if id != o.id {
			others[id] = addr
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	tr := raftnode.NewGRPCTransport(others)
	defer tr.Close()
	var raftLog *log.Logger // nil: raftnode discards Raft's own log
	if o.raftLog {
		raftLog = log.New(os.Stderr, fmt.Sprintf("raft %d: ", o.id), log.LstdFlags|log.Lmicroseconds)
	}
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	reg.MustRegister(serverInfo(o))
	m := newMetrics(reg)
	n, err := raftnode.Start(raftnode.Config{
		ID: o.id, Peers: ids, New: o.isNew, LogDir: logDir, StateDir: stateDir,
		FS: logFS(wal.OS{}), Rules: assign.DefaultConfig, Transport: tr,
		Tick: o.tick, ElectionTicks: o.electionTicks, ExpireEvery: o.expireEvery, Logf: logf, NoBatch: !o.batch,
		SnapshotEvery: o.snapshotEvery, KeepEntries: o.keepEntries, RaftLog: raftLog,
		OnCommitted: m.committed, OnSnapshot: m.snapshotTaken,
	})
	if err != nil {
		logf("%v", err)
		if errors.Is(err, wal.ErrUnsafe) {
			return marker.Exit(bootID, err, os.Stderr)
		}
		return 1
	}

	registerRaftGauges(reg, n.Status)

	unsafe := func(cause error) int { return marker.Exit(bootID, cause, os.Stderr) }
	stop := func(status int) int { return stopReplica(n, status, unsafe, logf) }
	raftLis, err := net.Listen("tcp", peers[o.id])
	if err != nil {
		logf("%v", err)
		return stop(1)
	}
	apiLis, err := net.Listen("tcp", o.listen)
	if err != nil {
		logf("%v", err)
		_ = raftLis.Close()
		return stop(1)
	}
	step := n.Step
	if o.raftLog { // count what each peer sends, for the status lines (watch.go)
		recv := newReceived()
		step = func(m *pb.Message) { recv.add(m.GetFrom()); n.Step(m) }
		done := make(chan struct{})
		defer close(done)
		go watch(done, time.Second, func() string { return replicaStatus(o.id, n, tr, recv) }, logf)
	}
	var metricsSrv *http.Server
	var metricsLis net.Listener
	if o.metrics != "" {
		if metricsLis, err = net.Listen("tcp", o.metrics); err != nil {
			logf("%v", err)
			_ = raftLis.Close()
			_ = apiLis.Close()
			return stop(1)
		}
		mux := http.NewServeMux()
		mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
		metricsSrv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	}
	raftSrv, apiSrv := raftnode.NewRaftServer(o.id, step), grpc.NewServer(grpc.StatsHandler(statsHandler{m}))
	geov1.RegisterAssignmentServiceServer(apiSrv, &service{node: n})
	errs := make(chan error, 3)
	go func() { errs <- raftSrv.Serve(raftLis) }()
	go func() { errs <- apiSrv.Serve(apiLis) }()
	metricsAddr := "none"
	if metricsSrv != nil {
		go func() { errs <- metricsSrv.Serve(metricsLis) }()
		metricsAddr = metricsLis.Addr().String()
	}
	fmt.Printf("assignd: id=%d raft=%s listen=%s metrics=%s batch=%v tick=%v election-ticks=%d\n", o.id, raftLis.Addr(), apiLis.Addr(), metricsAddr, o.batch, o.tick, o.electionTicks)

	status := 0
	select {
	case <-ctx.Done():
	case err := <-errs:
		logf("serving: %v", err)
		status = 1
	case <-n.Done():
		logf("the replica stopped: %v", n.Err())
		status = 1
	}
	// Whichever case won, a log that failed unsafely gets the marker first, before
	// anything else touches the log or the disk: stopping the servers and closing the
	// log could hang on a failed disk, and a kill then must find the marker written.
	if cause := n.Err(); errors.Is(cause, wal.ErrUnsafe) {
		return unsafe(cause)
	}
	fmt.Println("assignd: stopping")
	if metricsSrv != nil {
		_ = metricsSrv.Close()
	}
	apiSrv.Stop()
	raftSrv.Stop()
	status = stop(status)
	fmt.Printf("assignd: stalls: %s\n", stallsLine(n.Stalls()))
	fmt.Println("assignd: stopped")
	return status
}

// stallsLine says how long the replica went without a tick, and without a message of
// one term from each other replica, at the longest (raftnode.Stalls), on one line: the
// tests report it.
func stallsLine(s raftnode.Stalls) string {
	from := make([]uint64, 0, len(s.From))
	for id := range s.From {
		from = append(from, id)
	}
	sort.Slice(from, func(i, j int) bool { return from[i] < from[j] })
	var b strings.Builder
	fmt.Fprintf(&b, "the longest gap between two ticks %v", s.Tick.Round(time.Millisecond))
	for _, id := range from {
		fmt.Fprintf(&b, "; between two messages from replica %d %v", id, s.From[id].Round(time.Millisecond))
	}
	return b.String()
}

// stopper is the part of raftnode.Node that stopping it uses.
type stopper interface {
	Stop() error
	Err() error
}

// stopReplica stops r and returns the exit status: status, unless closing the log
// failed (1). Whatever the reason to stop, a replica whose log failed unsafely, as it
// ran or as it closed, exits through unsafe (the marker), before Stop when the failure
// is already known: a signal that came at the same moment as the failure must not hide
// it. A replica that failed for another reason exits with 1.
func stopReplica(r stopper, status int, unsafe func(error) int, logf func(string, ...any)) int {
	if early := r.Err(); errors.Is(early, wal.ErrUnsafe) {
		return unsafe(early) // before Stop, which could hang on the failed disk
	}
	stopErr := r.Stop()
	cause := r.Err() // the replica may have failed as it stopped
	if !errors.Is(cause, wal.ErrUnsafe) && errors.Is(stopErr, wal.ErrUnsafe) {
		cause = stopErr
	}
	if errors.Is(cause, wal.ErrUnsafe) {
		return unsafe(cause)
	}
	if stopErr != nil {
		logf("closing the log: %v", stopErr)
		return 1
	}
	if cause != nil {
		return 1 // the replica failed by itself, even if a signal came at the same moment
	}
	return status
}
