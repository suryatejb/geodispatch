//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	geov1 "github.com/suryatejb/geodispatch/api/geodispatch/v1"
	"github.com/suryatejb/geodispatch/internal/raftnode"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// The tests run replicas as processes: the test binary itself, re-run with this
// variable set, which makes it run main with the arguments after "--".
const asMain = "GEODISPATCH_ASSIGND_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(asMain) == "1" {
		for i, a := range os.Args {
			if a == "--" {
				os.Args = append([]string{"assignd"}, os.Args[i+1:]...)
				break
			}
		}
		// main defines its flags on the test binary's own set, beside the test flags
		// (and the fault flags of a faultinject build), and parses what follows "--".
		main()
		return
	}
	os.Exit(m.Run())
}

// replica is one assignd process.
type replica struct {
	id                 uint64
	raftAddr, apiAddr  string
	data, tmpfs, peers string
	cwd                string // the process's working directory
	cmd                *exec.Cmd
	out                *syncBuffer
	exited             chan struct{}
	exitErr            error
	started, ended     time.Time
	limitHit           bool          // the process was killed by its replicaLimit (read after exited)
	past               []*syncBuffer // the output of each earlier start, oldest first
	limit              time.Duration // the limit the current process runs under
	limitWanted        bool          // set by a test that kills a replica with its limit on purpose
	// reportf, if set, takes the replica's stalls line (start's cleanup) in place of the
	// test's log (for the test of the report itself).
	reportf func(format string, args ...any)
}

// replicaLimit is how long a replica process may run before it is killed. It must
// outlast the longest test: under the race detector on CI, a failure-test run took over
// a minute, and when this limit was a minute it killed two replicas mid-run, which
// looked like a replica that could not reach its peers (CI runs 51401152202 and
// 51410154257). A replica killed by it fails the test, saying so.
var replicaLimit = 5 * time.Minute // a variable only so that a test can shorten it

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// freeAddr returns a loopback address that was free a moment ago, with a port below the
// machine's ephemeral range. The kernel hands out a port for ":0" from that range, and
// outgoing connections take their source ports from it too: after the test closes its
// listener, any connection on the machine (the tests' own gRPC clients among them) can
// take the port before the replica binds it, and the replica then cannot listen and
// exits at once. Below the range, only another listener can take it. A port is not
// handed out again while the test that asked for it runs (the replicas of a group bind
// theirs only once all are chosen); it is taken back when that test ends. So t must be
// the test whose replicas use the address, not a subtest that ends before them.
func freeAddr(t *testing.T) string {
	t.Helper()
	low := ephemeralLow(t)
	handedOut.mu.Lock()
	defer handedOut.mu.Unlock()
	for range 100 {
		port := lowestTestPort + rand.IntN(low-lowestTestPort)
		if handedOut.ports[port] {
			continue
		}
		l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			continue // taken
		}
		addr := l.Addr().String()
		_ = l.Close()
		handedOut.ports[port] = true
		// Taken back when the test ends, after the cleanups registered later, which stop
		// its replicas, so that repeated runs in one process (-count) don't use them up.
		t.Cleanup(func() {
			handedOut.mu.Lock()
			defer handedOut.mu.Unlock()
			delete(handedOut.ports, port)
		})
		return addr
	}
	t.Fatalf("no free port found below %d in 100 tries", low)
	return ""
}

// handedOut are the ports freeAddr has returned in this process and not yet taken back.
var handedOut = struct {
	mu    sync.Mutex
	ports map[int]bool
}{ports: map[int]bool{}}

// lowestTestPort is the lowest port freeAddr uses: below it are the ports of common
// services.
const lowestTestPort = 10000

// ephemeralLow returns the first port of the machine's ephemeral range.
func ephemeralLow(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(data))
	if len(fields) != 2 {
		t.Fatalf("ip_local_port_range is %q, want two ports", data)
	}
	low, err := strconv.Atoi(fields[0])
	if err != nil || low < lowestTestPort+1000 {
		t.Fatalf("the ephemeral range starts at %q: the tests need it to start at %d or above, so that they have ports below it", fields[0], lowestTestPort+1000)
	}
	return low
}

// tmpfsDir is a directory for the boot-ID marker on /dev/shm, a tmpfs on Linux.
func tmpfsDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/dev/shm", "assignd-test-")
	if err != nil {
		t.Fatalf("no /dev/shm, which the marker's tests need: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// start runs the replica, for at most replicaLimit; the test's cleanup stops it if it
// is still running (as a signal stops it, so that it prints its stalls), and fails
// the test if the limit killed it (whatever else failed first, so a replica gone
// silent is never left unexplained). Its election timeout is 50 ticks of a 40 ms tick
// (a follower waits about 1.92 to 3.96 s), as the test clusters' in internal/raftnode,
// so that neither a leader slowed by its syncs on the CI runner nor the worst stall
// seen there (900 ms, #42) ends a leadership: the rule is a shortest wait of at least
// twice each (internal/raftnode's worstStall). A test about elections gives
// "-election-ticks" and "-tick" again in extra, and the last value wins.
func (r *replica) start(t *testing.T, extra ...string) {
	t.Helper()
	limit := replicaLimit
	// The time the limit's clock starts, taken before it does, so that a replica the
	// limit kills is never recorded as living less than the limit.
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	args := []string{"-test.run=^$", "--", "-id", fmt.Sprint(r.id), "-peers", r.peers, "-listen", r.apiAddr,
		"-data", r.data, "-tmpfs-dir", r.tmpfs, "-tick", testReplicaTick.String(), "-expire-every", "200ms", "-election-ticks", fmt.Sprint(testReplicaElectionTicks)}
	if batchOff() {
		args = append(args, "-batch=false")
	}
	args = append(args, extra...)
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	if r.cwd == "" {
		r.cwd = t.TempDir() // so that a relative path stays out of the source tree
	}
	cmd.Dir = r.cwd
	cmd.Env = append(os.Environ(), asMain+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} // gone with the test binary
	if r.out != nil {
		r.past = append(r.past, r.out)
	}
	r.out = &syncBuffer{}
	cmd.Stdout, cmd.Stderr = r.out, r.out
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	exited := make(chan struct{})
	r.cmd, r.exited, r.started, r.limitHit, r.limit = cmd, exited, started, false, limit
	// This process's own end, for its cleanup, which runs after the replica may have
	// been started again.
	var hit bool
	var ended time.Time
	go func() {
		err := cmd.Wait()
		hit, ended = ctx.Err() == context.DeadlineExceeded, time.Now()
		r.exitErr, r.limitHit, r.ended = err, hit, ended
		cancel()
		close(exited)
	}()
	out := r.out
	t.Cleanup(func() {
		// A replica still running is stopped as a signal stops it, so that it prints its
		// stalls (stallsLine), and killed if it has not exited within 5 s. The stalls of
		// each run of a replica, this one's, are reported (a report line, which CI's
		// testgate prints whether the test passes or not); a replica killed before has
		// none to report.
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
		if hit && !r.limitWanted {
			t.Errorf("replica %d %s", r.id, limitNote(limit, ended.Sub(started)))
		}
		// A replica that started ran in the mode the tests run in: its flag says so, and
		// so does the line raftnode writes when it starts, from the Config it was given
		// (the start line comes after raftnode has started).
		if s := out.String(); strings.Contains(s, "assignd: id=") {
			if !strings.Contains(s, fmt.Sprintf(" batch=%v ", !batchOff())) {
				t.Errorf("replica %d did not run with batch=%v:\n%s", r.id, !batchOff(), s)
			}
			if !strings.Contains(s, fmt.Sprintf("replica %d starts: proposals batched=%v\n", r.id, !batchOff())) {
				t.Errorf("replica %d's raftnode did not start with proposals batched=%v:\n%s", r.id, !batchOff(), s)
			}
		}
		report := t.Logf
		if r.reportf != nil {
			report = r.reportf
		}
		for _, l := range strings.Split(out.String(), "\n") {
			if rest, ok := strings.CutPrefix(l, "assignd: stalls: "); ok {
				report("report: stalls: replica %d: %s; the tick is %s, election ticks %s", r.id, rest, lastFlag(args, "-tick"), lastFlag(args, "-election-ticks"))
			}
		}
	})
}

// batchOff reports whether the tests run their replicas with batching off
// (GEODISPATCH_TEST_BATCH=off). Any other value but empty fails the test run, so that a
// misspelt mode can't pass for the default.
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

// limitNote says that a replica's process was killed by its limit, and how long it ran.
func limitNote(limit, lived time.Duration) string {
	return fmt.Sprintf("was killed by its limit of %v, %v after it started: the test ran longer than a replica may", limit, lived.Round(100*time.Millisecond))
}

// endNote says how the replica's process ended, once that is recorded (after exited).
func (r *replica) endNote() string {
	if r.limitHit {
		return limitNote(r.limit, r.ended.Sub(r.started))
	}
	return fmt.Sprintf("had exited (%v)", r.exitErr)
}

// lastFlag returns the value a flag was last given in args (the one the replica runs
// with), or "" if it was not given. It reads "-flag value" and "-flag=value", the forms
// the tests use, not the "--flag" forms the flag package also takes.
func lastFlag(args []string, flag string) string {
	v := ""
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			v = args[i+1]
		} else if after, ok := strings.CutPrefix(a, flag+"="); ok {
			v = after
		}
	}
	return v
}

// failedKill fails the test for a kill that failed with err (most likely because the
// replica had already exited), with how the replica exited and all it printed: the
// output is read once the process's end is recorded, so that none is cut off.
func (r *replica) failedKill(t *testing.T, err error) {
	t.Helper()
	select {
	case <-r.exited:
		t.Fatalf("killing replica %d: %v; it %s; its output:\n%s", r.id, err, r.endNote(), r.out)
	case <-time.After(5 * time.Second):
		t.Fatalf("killing replica %d: %v; its end not recorded within 5 s; its output:\n%s", r.id, err, r.out)
	}
}

// wait waits for the process to exit, and returns its exit status.
func (r *replica) wait(t *testing.T, within time.Duration) int {
	t.Helper()
	select {
	case <-r.exited:
	case <-time.After(within):
		t.Fatalf("replica %d still runs after %v; output:\n%s", r.id, within, r.out)
	}
	var ee *exec.ExitError
	if errors.As(r.exitErr, &ee) {
		return ee.ExitCode()
	}
	if r.exitErr != nil {
		t.Fatalf("replica %d: %v", r.id, r.exitErr)
	}
	return 0
}

func (r *replica) client(t *testing.T) geov1.AssignmentServiceClient {
	t.Helper()
	conn, err := grpc.NewClient(r.apiAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return geov1.NewAssignmentServiceClient(conn)
}

func group(t *testing.T, n int) []*replica {
	t.Helper()
	tmpfs := tmpfsDir(t)
	rs := make([]*replica, n)
	var peers []string
	for i := range rs {
		rs[i] = &replica{id: uint64(i + 1), raftAddr: freeAddr(t), apiAddr: freeAddr(t), data: diskTempDir(t), tmpfs: tmpfs}
		peers = append(peers, fmt.Sprintf("%d=%s", i+1, rs[i].raftAddr))
	}
	for _, r := range rs {
		r.peers = strings.Join(peers, ",")
	}
	return rs
}

// retry calls f until it returns a result, while the error says the outcome is unknown
// or there is no leader yet (UNAVAILABLE, DEADLINE_EXCEEDED), for up to 20 s.
func retry[T any](t *testing.T, f func(ctx context.Context) (T, error)) T {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		res, err := f(ctx)
		cancel()
		if err == nil {
			return res
		}
		if c := status.Code(err); (c != codes.Unavailable && c != codes.DeadlineExceeded) || time.Now().After(deadline) {
			t.Fatalf("%v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Three replicas as processes on 127.0.0.1. An assignment is made through replica 2;
// replica 1 is killed (SIGKILL), whichever led, and an update goes through the other
// two; then they are killed too, and all three restart from their logs. A retry of the
// assign through replica 1 returns the first result, and the update is there.
func TestThreeReplicas(t *testing.T) {
	rs := group(t, 3)
	for _, r := range rs {
		r.start(t, "-new")
	}
	c2 := rs[1].client(t)
	upd := retry(t, func(ctx context.Context) (*geov1.UpdateVehicleResponse, error) {
		return c2.UpdateVehicle(ctx, &geov1.UpdateVehicleRequest{VehicleId: "v1", Seq: 1, Status: geov1.SelfStatus_SELF_STATUS_AVAILABLE})
	})
	if upd.GetResult().GetCode() != geov1.ResultCode_RESULT_CODE_OK {
		t.Fatalf("update: %v", upd)
	}
	req := &geov1.AssignRequest{VehicleId: "v1", ExpectedVersion: upd.GetResult().GetVehicleVersion(), RiderId: "r1", IdempotencyKey: "k1"}
	first := retry(t, func(ctx context.Context) (*geov1.AssignResponse, error) { return c2.Assign(ctx, req) })
	if first.GetResult().GetCode() != geov1.ResultCode_RESULT_CODE_OK || first.GetResult().GetAssignment().GetId() == "" {
		t.Fatalf("assign: %v", first)
	}
	if err := rs[0].cmd.Process.Signal(syscall.SIGKILL); err != nil {
		rs[0].failedKill(t, err)
	}
	rs[0].wait(t, 5*time.Second)
	again := retry(t, func(ctx context.Context) (*geov1.UpdateVehicleResponse, error) {
		return c2.UpdateVehicle(ctx, &geov1.UpdateVehicleRequest{VehicleId: "v2", Seq: 1, Status: geov1.SelfStatus_SELF_STATUS_AVAILABLE})
	})
	if again.GetResult().GetCode() != geov1.ResultCode_RESULT_CODE_OK {
		t.Fatalf("update after the kill: %v", again)
	}
	// Now every replica goes down at once, so nothing acknowledged survives in memory:
	// all three restart from their logs.
	for _, r := range rs[1:] {
		if err := r.cmd.Process.Signal(syscall.SIGKILL); err != nil {
			r.failedKill(t, err)
		}
		r.wait(t, 5*time.Second)
	}
	for _, r := range rs {
		r.start(t)
	}
	c1 := rs[0].client(t)
	retried := retry(t, func(ctx context.Context) (*geov1.AssignResponse, error) { return c1.Assign(ctx, req) })
	if !retried.GetResult().GetRetried() || retried.GetResult().GetAssignment().GetId() != first.GetResult().GetAssignment().GetId() {
		t.Fatalf("the retried assign after every replica restarted: %v; the first: %v", retried, first)
	}
	v2 := retry(t, func(ctx context.Context) (*geov1.UpdateVehicleResponse, error) {
		return c1.UpdateVehicle(ctx, &geov1.UpdateVehicleRequest{VehicleId: "v2", Seq: 1, Status: geov1.SelfStatus_SELF_STATUS_AVAILABLE})
	})
	if v2.GetResult().GetCode() != geov1.ResultCode_RESULT_CODE_STALE_SEQ {
		t.Fatalf("the update made while replica 1 was down, sent again after the restart: %v, want STALE_SEQ (it was applied)", v2)
	}
	for _, r := range rs {
		if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			r.failedKill(t, err)
		}
	}
	for _, r := range rs {
		if code := r.wait(t, 15*time.Second); code != 0 {
			t.Fatalf("replica %d exited with %d after SIGTERM; output:\n%s", r.id, code, r.out)
		}
	}
	// A replica stopped by a signal prints its stalls, which the tests report: the
	// longest tick gap, and a message gap for at least the leader, which every replica
	// heard from (a follower hears from the leader alone, mostly).
	for _, r := range rs {
		out := r.out.String()
		if !strings.Contains(out, "assignd: stalls: the longest gap between two ticks ") || !strings.Contains(out, "; between two messages from replica ") {
			t.Fatalf("replica %d stopped by a signal printed no stalls, or no message gap; output:\n%s", r.id, out)
		}
	}
}

// A test replica still running as its test ends is stopped by a signal, and its stalls
// are reported, with its timing.
func TestATestReplicaReportsItsStalls(t *testing.T) {
	var lines []string
	t.Run("replica", func(t *testing.T) {
		r := group(t, 1)[0]
		r.reportf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
		r.start(t, "-new")
		for deadline := time.Now().Add(10 * time.Second); !strings.Contains(r.out.String(), "assignd: id="); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the replica did not start within 10 s; output:\n%s", r.out)
			}
		}
		time.Sleep(3 * testReplicaTick) // a few ticks, so that there is a gap between two
	}) // its cleanup, which stops it and reports, has run
	want := regexp.MustCompile(`^report: stalls: replica 1: the longest gap between two ticks [0-9.]+m?s; the tick is 40ms, election ticks 50$`)
	if len(lines) != 1 || !want.MatchString(lines[0]) {
		t.Fatalf("the replica reported %q, want one line like %v", lines, want)
	}
}

// stallsLine gives the tick gap, then each sender's message gap in the order of their
// IDs, rounded to the millisecond.
func TestStallsLine(t *testing.T) {
	got := stallsLine(raftnode.Stalls{Tick: 25400 * time.Microsecond, From: map[uint64]time.Duration{
		3: 40 * time.Millisecond, 1: 10 * time.Millisecond, 2: 20600 * time.Microsecond}})
	if want := "the longest gap between two ticks 25ms; between two messages from replica 1 10ms; between two messages from replica 2 21ms; between two messages from replica 3 40ms"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
}

// lastFlag gives a flag's last value, in either form ("-tick 200ms" or "-tick=200ms"),
// as the flag package takes the last one.
func TestLastFlag(t *testing.T) {
	args := []string{"-tick", "30ms", "-election-ticks", "50", "-tick=200ms", "-ticks", "9"}
	if got := lastFlag(args, "-tick"); got != "200ms" {
		t.Errorf("-tick: %q, want the last value, 200ms", got)
	}
	if got := lastFlag(args, "-election-ticks"); got != "50" {
		t.Errorf("-election-ticks: %q, want 50", got)
	}
	if got := lastFlag(args, "-new"); got != "" {
		t.Errorf("-new, not given: %q, want none", got)
	}
}

// A replica started without -new and without a log refuses to start.
func TestLostLogRefusesTheStart(t *testing.T) {
	r := group(t, 1)[0]
	r.start(t)
	if code := r.wait(t, 10*time.Second); code != 1 || !strings.Contains(r.out.String(), "no log") {
		t.Fatalf("exit %d; output:\n%s", code, r.out)
	}
}

// The process refuses to start with an -id not in -peers, a relative -data, a -data
// on a memory file system, a relative -tmpfs-dir, a -tmpfs-dir on a disk (the
// marker's own check), or an -election-ticks under 2 or over 100 (the replica's own
// check, which names the value it was given, so it shows that the flag reaches the
// replica); the first four before it touches the directory refused.
func TestStartRefusesBadArguments(t *testing.T) {
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"-id", "9"}, "-id 9 is not one of -peers"},
		{[]string{"-data", "relative/dir"}, "-data must be an absolute path"},
		{[]string{"-data", tmpfsDir(t)}, "not a local disk"},
		{[]string{"-tmpfs-dir", "relative/shm"}, "-tmpfs-dir must be an absolute path"},
		{[]string{"-tmpfs-dir", diskTempDir(t)}, "not on a tmpfs"},
		{[]string{"-election-ticks", "1"}, "ElectionTicks is 1;"},
		{[]string{"-election-ticks", "101"}, "ElectionTicks is 101, over the most allowed, 100: a failover waits"},
	} {
		r := group(t, 1)[0]
		r.start(t, append([]string{"-new"}, c.args...)...)
		if code := r.wait(t, 10*time.Second); code != 1 || !strings.Contains(r.out.String(), c.says) {
			t.Errorf("%v: exit %d, want 1 saying %q; output:\n%s", c.args, code, c.says, r.out)
		}
		data := c.args[len(c.args)-1]
		if !filepath.IsAbs(data) {
			data = filepath.Join(r.cwd, data)
		}
		for _, sub := range []string{"wal", "state"} {
			if _, err := os.Stat(filepath.Join(data, sub)); c.args[0] == "-data" && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%v: the refused start made %s (%v)", c.args, sub, err)
			}
		}
		if c.args[0] == "-tmpfs-dir" && !filepath.IsAbs(c.args[1]) {
			if _, err := os.Stat(filepath.Join(r.cwd, c.args[1])); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%v: the refused start made the directory (%v)", c.args, err)
			}
		}
	}
}

// The log's directory may not be the root of a file system, where lost+found would make
// the log refuse to open; inside one, or not made yet, it may. Links are followed.
func TestLogDirOnAVolumeRootIsRefused(t *testing.T) {
	// /dev/shm and its parent /dev both have inode 1, but /proc has inode 1 and its parent /
	// has inode 2: only a check of the device as well refuses /proc.
	for _, root := range []string{"/", "/dev/shm", "/proc"} {
		if err := notAVolumeRoot(root); err == nil || !strings.Contains(err.Error(), "root of a file system") {
			t.Errorf("%s, the root of a file system: %v", root, err)
		}
	}
	if err := checkLogDir("/"); err == nil || !strings.Contains(err.Error(), "root of a file system") {
		t.Errorf("/ through the log directory's check: %v", err)
	}
	dir := diskTempDir(t)
	link := dir + "/shm"
	if err := os.Symlink("/dev/shm", link); err != nil {
		t.Fatal(err)
	}
	if err := checkLogDir(link); err == nil {
		t.Errorf("%s, a link to the root of a file system, was accepted", link)
	}
	defer func(old func(string) (uint32, error)) { fsType = old }(fsType)
	fsType = func(string) (uint32, error) { return 0xef53, nil } // ext4: only the root check refuses
	if err := checkLogDir(link); err == nil || !strings.Contains(err.Error(), "root of a file system") {
		t.Errorf("%s, a link to the root of a file system: %v", link, err)
	}
	// A link to a directory inside a file system is accepted, though the link itself
	// sits elsewhere: here, inside /dev/shm, a file system whose root is refused.
	shm := tmpfsDir(t)
	inside := shm + "/wal-link"
	if err := os.Symlink(dir, inside); err != nil {
		t.Fatal(err)
	}
	for _, ok := range []string{dir, dir + "/wal", dir + "/not/yet/made", inside, inside + "/wal"} {
		if err := checkLogDir(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
}

// The log's directory must be on a local disk: a network or user-space file system is
// refused, by the file system's magic number.
func TestLogDirNotOnALocalDiskIsRefused(t *testing.T) {
	dir, nfs, links := diskTempDir(t), diskTempDir(t), diskTempDir(t) // made before fsType is faked
	if err := checkLogDir(dir); err != nil {
		t.Fatalf("%s, on a local disk: %v", dir, err)
	}
	defer func(old func(string) (uint32, error)) { fsType = old }(fsType)
	for _, c := range []struct {
		magic uint32
		ok    bool
	}{{0x6969, false}, {0xff534d42, false}, {0xfe534d42, false}, {0x517b, false}, {0x01021997, false}, {0x65735546, false},
		{0x01021994, false} /* tmpfs */, {0x858458f6, false} /* ramfs */, {0x7461636f, false}, /* OCFS2 */
		{0xef53, true} /* ext4 */, {0x58465342, true} /* xfs */, {0x9123683e, true} /* btrfs */, {0x794c7630, true} /* overlay */} {
		fsType = func(string) (uint32, error) { return c.magic, nil }
		err := checkDataDirs(dir+"/wal", dir+"/state")
		if (err == nil) != c.ok || !c.ok && !strings.Contains(err.Error(), "not a local disk") {
			t.Errorf("a file system with magic %#x: %v, want accepted %v", c.magic, err, c.ok)
		}
	}
	// Every file system refused, and only those. The numbers are a second copy, typed
	// from the kernel's headers (magic.h, and the file systems' own) and from the
	// out-of-tree file systems' sources (Lustre, GPFS, BeeGFS): it catches a change to
	// the list, not a number typed wrong in both.
	want := map[uint32]string{
		0x01021994: "tmpfs", 0x858458f6: "ramfs", 0x6969: "NFS", 0x517b: "SMB", 0xff534d42: "CIFS",
		0xfe534d42: "SMB2", 0x01021997: "9P", 0x00c36400: "Ceph", 0x5346414f: "AFS", 0x6b414653: "kAFS",
		0x0bd00bd0: "Lustre", 0x73757245: "Coda", 0x47504653: "GPFS", 0x7461636f: "OCFS2", 0x01161970: "GFS2",
		0x20030528: "OrangeFS", 0x19830326: "BeeGFS", 0x65735546: "FUSE", 0x786f4256: "vboxsf",
	}
	if len(notLocal) != len(want) {
		t.Errorf("%d file systems are refused, want %d", len(notLocal), len(want))
	}
	for magic, name := range want {
		fsType = func(string) (uint32, error) { return magic, nil }
		if err := checkLogDir(dir + "/wal"); err == nil || !strings.Contains(err.Error(), " on "+name+" ") {
			t.Errorf("%s (%#x): %v", name, magic, err)
		}
	}
	// The state directory is checked on its own: here it is a link to a directory on
	// NFS, beside a log on ext4.
	if err := os.Symlink(nfs, dir+"/state"); err != nil {
		t.Fatal(err)
	}
	fsType = func(d string) (uint32, error) {
		if d == nfs {
			return 0x6969, nil
		}
		return 0xef53, nil
	}
	if err := checkDataDirs(dir+"/wal", dir+"/state"); err == nil || !strings.Contains(err.Error(), "the state directory") {
		t.Errorf("a state directory on NFS: %v", err)
	}
	if err := os.Remove(dir + "/state"); err != nil {
		t.Fatal(err)
	}
	// And the log's directory on its own: on NFS, beside a state directory on ext4.
	if err := os.Symlink(nfs, dir+"/wal"); err != nil {
		t.Fatal(err)
	}
	if err := checkDataDirs(dir+"/wal", dir+"/state"); err == nil || !strings.Contains(err.Error(), "the log directory") {
		t.Errorf("a log directory on NFS: %v", err)
	}
	if err := os.Remove(dir + "/wal"); err != nil {
		t.Fatal(err)
	}
	// The directory asked is the one the log will be in, links followed.
	fsType = func(d string) (uint32, error) {
		if d != dir {
			return 0, fmt.Errorf("asked of %s, want %s", d, dir)
		}
		return 0xef53, nil
	}
	link := links + "/link"
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if err := checkLogDir(link + "/wal"); err != nil {
		t.Error(err)
	}
}

// diskTempDir is a temporary directory on a local disk, as a replica needs: the test's
// own, or, where that is on a memory file system (/tmp is tmpfs on some systems), one
// under the home directory. With neither, the test fails rather than run on a
// directory the replica would refuse.
func diskTempDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if onALocalDisk("", d) == nil {
		return d
	}
	home, err := os.UserHomeDir()
	if err == nil {
		var h string
		if h, err = os.MkdirTemp(home, "assignd-test-"); err == nil {
			t.Cleanup(func() { _ = os.RemoveAll(h) })
			if err = onALocalDisk("", h); err == nil {
				return h
			}
		}
	}
	t.Fatalf("no temporary directory on a local disk: %s is not one, nor the home directory (%v)", d, err)
	return ""
}

// A replica started without -election-ticks runs with the production timeout.
func TestElectionTicksFlagDefault(t *testing.T) {
	fs := flag.NewFlagSet("assignd", flag.ContinueOnError)
	o := defineFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if o.electionTicks != raftnode.DefaultElectionTicks {
		t.Fatalf("-election-ticks defaults to %d, not raftnode.DefaultElectionTicks (%d)", o.electionTicks, raftnode.DefaultElectionTicks)
	}
}

// A bad flag is refused with status 1, not the flag package's 2.
func TestBadFlagExitsWith1(t *testing.T) {
	r := group(t, 1)[0]
	r.start(t, "-no-such-flag")
	if code := r.wait(t, 10*time.Second); code != 1 {
		t.Fatalf("exit %d, want 1; output:\n%s", code, r.out)
	}
}

// -listen must name a host: ":port" would serve the API on every interface without
// saying so.
func TestBadListenAddressIsRefused(t *testing.T) {
	r := group(t, 1)[0]
	r.start(t, "-new", "-listen", ":50061")
	if code := r.wait(t, 10*time.Second); code != 1 || !strings.Contains(r.out.String(), "-listen") {
		t.Fatalf("exit %d, want 1 for -listen; output:\n%s", code, r.out)
	}
}

// Without TLS, the process refuses an address beyond the machine, -listen's, a peer's
// or -metrics', before it touches its data directory.
func TestNonLoopbackAddressIsRefused(t *testing.T) {
	for _, args := range [][]string{
		{"-listen", net.JoinHostPort(net.IPv6unspecified.String(), "50061")}, // built: see v4
		{"-listen", net.JoinHostPort(net.IPv4zero.String(), "50061")},
		{"-peers", "1=127.0.0.1:50071,2=example.test:50072"},
		{"-peers", "1=" + net.JoinHostPort(net.IPv4zero.String(), "50071")}, // its own Raft address
		{"-metrics", net.JoinHostPort(net.IPv4zero.String(), "50081")},
		{"-metrics", "localhost:50081"},
	} {
		r := group(t, 1)[0]
		r.start(t, append([]string{"-new"}, args...)...)
		if code := r.wait(t, 10*time.Second); code != 1 || !strings.Contains(r.out.String(), "is not a loopback address") {
			t.Errorf("%v: exit %d, want 1 saying it is not a loopback address; output:\n%s", args, code, r.out)
		}
		for _, sub := range []string{"wal", "state"} {
			if _, err := os.Stat(filepath.Join(r.data, sub)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%v: the refused start made %s (%v)", args, sub, err)
			}
		}
	}
}

type fakeReplica struct {
	stopErr, err error
	errAfterStop error // Err once stopped, if set: the replica failed as it stopped
	stopped      *bool
}

func (f fakeReplica) Stop() error { *f.stopped = true; return f.stopErr }
func (f fakeReplica) Err() error {
	if *f.stopped && f.errAfterStop != nil {
		return f.errAfterStop
	}
	return f.err
}

// Every exit after Start goes through stopReplica, which sends a log that failed
// unsafely to the marker whatever the reason to stop: a signal at the same moment as
// the failure, or the failure only as the log closed.
func TestStopRoutesUnsafeThroughTheMarker(t *testing.T) {
	unsafe := fmt.Errorf("%w: wrapped", wal.ErrUnsafe)
	for _, c := range []struct {
		name         string
		r            fakeReplica
		status, want int
		marker       bool
	}{
		{"a signal, nothing failed", fakeReplica{}, 0, 0, false},
		{"a signal as the log failed", fakeReplica{err: fmt.Errorf("%w: %w", raftnode.ErrStopped, unsafe)}, 0, 3, true},
		{"the log failed as it closed", fakeReplica{stopErr: unsafe}, 0, 3, true},
		{"the replica stopped for another reason", fakeReplica{err: raftnode.ErrBadEntry}, 1, 1, false},
		{"a signal as the replica failed for another reason", fakeReplica{err: raftnode.ErrBadEntry}, 0, 1, false},
		{"the replica failed unsafely as it stopped", fakeReplica{errAfterStop: unsafe}, 0, 3, true},
		{"closing the log failed otherwise", fakeReplica{stopErr: errors.New("close")}, 0, 1, false},
	} {
		called, stopped := false, false
		c.r.stopped = &stopped
		got := stopReplica(c.r, c.status, func(err error) int {
			if !errors.Is(err, wal.ErrUnsafe) {
				t.Errorf("%s: the marker got %v", c.name, err)
			}
			// A failure known before stopping gets the marker before Stop.
			if c.r.err != nil && stopped {
				t.Errorf("%s: the replica was stopped before the marker was written", c.name)
			}
			called = true
			return 3
		}, func(string, ...any) {})
		if got != c.want || called != c.marker {
			t.Errorf("%s: status %d, marker %v; want %d, %v", c.name, got, called, c.want, c.marker)
		}
	}
}

// The replicas' ports are below the machine's ephemeral range, where no outgoing
// connection takes one, and at or above lowestTestPort. The range is read here on its
// own, not through ephemeralLow, so that a wrong reading there is caught.
func TestReplicaPortsAreBelowTheEphemeralRange(t *testing.T) {
	data, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err != nil {
		t.Fatal(err)
	}
	var low, high int
	if n, err := fmt.Sscan(string(data), &low, &high); n != 2 || err != nil {
		t.Fatalf("ip_local_port_range is %q: %v", data, err)
	}
	// 1,000 ports out of about 22,000: chosen at random with no check, two would be the
	// same in all but fewer than one run in a billion (e^-21).
	seen := map[int]bool{}
	for range 1000 {
		addr := freeAddr(t)
		_, p, err := net.SplitHostPort(addr)
		port, _ := strconv.Atoi(p)
		if err != nil || port < lowestTestPort || port >= low {
			t.Fatalf("freeAddr gave %s: want a port from %d to %d, below the ephemeral range", addr, lowestTestPort, low-1)
		}
		if seen[port] {
			t.Fatalf("freeAddr gave port %d twice", port)
		}
		seen[port] = true
	}
}

// A port is held while the test that asked for it runs, and taken back when it ends.
func TestReplicaPortsAreTakenBackWhenTheTestEnds(t *testing.T) {
	var port int
	held := func() bool {
		handedOut.mu.Lock()
		defer handedOut.mu.Unlock()
		return handedOut.ports[port]
	}
	t.Run("asks", func(t *testing.T) {
		_, p, err := net.SplitHostPort(freeAddr(t))
		if err != nil {
			t.Fatal(err)
		}
		if port, err = strconv.Atoi(p); err != nil {
			t.Fatal(err)
		}
		if !held() {
			t.Fatalf("port %d is not held while its test runs", port)
		}
	})
	if held() {
		t.Fatalf("port %d is still held after its test ended", port)
	}
}

// A replica past its limit is killed, and that is recorded, so that the test fails
// saying so instead of showing a replica that went silent.
func TestAReplicaPastItsLimitIsRecorded(t *testing.T) {
	defer func(d time.Duration) { replicaLimit = d }(replicaLimit)
	replicaLimit = 2 * time.Second
	r := group(t, 1)[0]
	r.limitWanted = true // this test wants the kill: the cleanup is not to fail it
	r.start(t, "-new")
	select {
	case <-r.exited:
	case <-time.After(15 * time.Second):
		t.Fatalf("replica %d still runs 15 s after its limit of %v", r.id, replicaLimit)
	}
	if !r.limitHit {
		t.Fatalf("replica %d ended (%v) without its limit being recorded", r.id, r.exitErr)
	}
	if note := r.endNote(); !strings.Contains(note, "was killed by its limit of 2s") {
		t.Fatalf("how it ended, as a failed kill would say: %q", note)
	}
	if lived := r.ended.Sub(r.started); lived < 2*time.Second || lived > 10*time.Second {
		t.Fatalf("recorded as running %v under a 2 s limit", lived)
	}
}

// The test replicas' timing (replica.start). worstStall is internal/raftnode's: the
// worst stall seen on the CI runner (#42), which the timing must withstand twice over.
// The two packages cannot share a test constant, so each keeps its own; the notes of
// #42's fix give its source.
const (
	testReplicaTick          = 40 * time.Millisecond
	testReplicaElectionTicks = 50
	worstStall               = 900 * time.Millisecond
	// electionTestTick is the tick of the tests about elections, which run at production's
	// 10 ticks (productionTicks), as internal/raftnode's electionTestTick.
	electionTestTick = 250 * time.Millisecond
)

// The tests about elections run at production's 10 ticks of electionTestTick: a
// follower's shortest wait, about ElectionTicks-2 ticks, is at least twice worstStall.
func TestTheElectionTestsWithstandTheWorstStall(t *testing.T) {
	if wait := (raftnode.DefaultElectionTicks - 2) * electionTestTick; wait < 2*worstStall {
		t.Fatalf("the tests about elections' shortest wait, %v, is under twice the worst stall seen on CI (%v)", wait, worstStall)
	}
}

// The test replicas run at 50 ticks of 40 ms (replica.start), not the production 10, as
// the tests that are not about elections must: a replica says its timing as it starts.
// A follower's shortest wait, about ElectionTicks-2 ticks, is at least twice worstStall.
func TestTestReplicasRunAtFiftyTicks(t *testing.T) {
	if wait := (testReplicaElectionTicks - 2) * testReplicaTick; wait < 2*worstStall {
		t.Fatalf("the test replicas' shortest wait, %v, is under twice the worst stall seen on CI (%v)", wait, worstStall)
	}
	r := group(t, 1)[0]
	r.start(t, "-new")
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(r.out.String(), "assignd: id="); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the replica did not start within 10 s; output:\n%s", r.out)
		}
	}
	if !strings.Contains(r.out.String(), " tick=40ms election-ticks=50\n") {
		t.Fatalf("a test replica does not run at the test tick and 50 ticks; output:\n%s", r.out)
	}
}
