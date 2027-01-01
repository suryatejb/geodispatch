//go:build linux

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	geov1 "github.com/suryatejb/geodispatch/api/geodispatch/v1"
	"github.com/suryatejb/geodispatch/check/history"
	"github.com/suryatejb/geodispatch/internal/raftnode"
)

// The Phase 1 failure test: three replicas as processes on 127.0.0.1. One follower is
// stopped; clients run assign and complete cycles, recorded; the leader is killed
// (SIGKILL) under load; the load goes on; the stopped follower restarts and must catch
// up from a snapshot, the leader having compacted its log. Then every acknowledged
// assignment is sent again with its idempotency key and must come back as the same
// assignment, and the write unavailability is measured. check/history checks the run.
//
// The three known-bad runs are run for real, and the checks must flag each with exactly
// its own problems: one where the "kill" hits the other follower, so the leader is never
// killed; one where snapshots are so rare that the lagging replica catches up from the
// log; one where the clients pause before the kill, so it is not under load.
func TestFailureLeaderKilledUnderLoad(t *testing.T) {
	tick, measured, err := failureTick(os.Getenv(failureTickEnv))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		mode failureMode
		want []string // the problems the checks must report; none for a good run
	}{
		{"leader killed", failureMode{}, nil},
		{"known bad: the leader is never killed", failureMode{killFollower: true}, []string{"the leader was not killed", "no new leader after the kill"}},
		{"known bad: the lagging replica catches up from the log", failureMode{noSnapshots: true}, []string{"caught up without installing a snapshot"}},
		{"known bad: the kill is not under load", failureMode{idleAtKill: true}, []string{"the kill was not under load"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if !caseRuns(measured, c.want != nil) {
				// Skipped, not left out: an ordinary run of the tests with
				// failureTickEnv set then shows the skip, which CI's gate fails.
				t.Skip("a measurement runs the good case only (failureTick)")
			}
			run, rec := runFailure(t, c.mode, tick)
			rep := history.Check(run)
			elected := "no new leader's line after the kill"
			if !run.ElectedAt.IsZero() {
				elected = fmt.Sprintf("new leader's line %v after the kill", rep.Election)
			}
			t.Logf("%d ops: %d assignments acknowledged, %d outcomes unknown, %d refused; %s; first write answered %v after it, every client %v after it (each: %v); longest gap %v; problems: %q",
				rep.Total, rep.Acknowledged, rep.Unknown, rep.Failed, elected, rep.FirstAnswered, rep.Unavailable, rep.Resume, rep.LongestGap, rep.Problems)
			saveReport(t, c.name, run, rep, tick, rec)
			if c.want == nil && len(rep.Problems) != 0 {
				t.Fatalf("problems: %q", rep.Problems)
			}
			// A known-bad run must be flagged with exactly its own problems: flagged for
			// another reason as well, it would show nothing about these checks.
			for _, w := range c.want {
				if !strings.Contains(strings.Join(rep.Problems, "\n"), w) {
					t.Errorf("the known-bad run was not flagged with %q: problems %q", w, rep.Problems)
				}
			}
			for _, p := range rep.Problems {
				if !slices.ContainsFunc(c.want, func(w string) bool { return strings.Contains(p, w) }) {
					t.Errorf("the run was also flagged with %q", p)
				}
			}
		})
	}
}

type failureMode struct {
	killFollower bool // kill a follower instead of the leader
	noSnapshots  bool // snapshots too rare for the lagging replica to need one
	idleAtKill   bool // the clients pause from before the kill until after it
}

// failureTickEnv chooses the failure test's tick. Unset, the replicas run at the tick of
// the tests about elections (electionTestTick), at production's 10 ticks, as in CI and
// every other run of the tests. "production" runs them at assignd's own default tick,
// production's, for a measurement of the failover (bench/failover.sh, #66), and then only
// the good case runs: the known-bad cases check the checks, which CI does at the test
// tick. Any other value is refused.
const failureTickEnv = "GEODISPATCH_FAILURE_TICK"

// failureTick reads failureTickEnv's value: the tick, and whether the run is a
// measurement.
func failureTick(v string) (time.Duration, bool, error) {
	switch v {
	case "":
		return electionTestTick, false, nil
	case "production":
		return productionTick(), true, nil
	default:
		return 0, false, fmt.Errorf("%s=%q: the only value it takes is \"production\"", failureTickEnv, v)
	}
}

// caseRuns says whether a case of the failure test runs: every case does, except that a
// measurement skips the known-bad ones, which check the checks.
func caseRuns(measured, knownBad bool) bool {
	return !measured || !knownBad
}

// A measurement skips only the known-bad cases; every other run runs them all.
func TestAMeasurementSkipsOnlyTheKnownBadCases(t *testing.T) {
	for _, c := range []struct{ measured, knownBad, runs bool }{
		{false, false, true}, {false, true, true}, {true, false, true}, {true, true, false},
	} {
		if got := caseRuns(c.measured, c.knownBad); got != c.runs {
			t.Errorf("measured %v, known bad %v: runs %v, want %v", c.measured, c.knownBad, got, c.runs)
		}
	}
}

// productionTick is assignd's default tick, the one production runs at.
func productionTick() time.Duration {
	return defineFlags(flag.NewFlagSet("assignd", flag.ContinueOnError)).tick
}

// A measurement runs at production's tick and says so; anything else is refused.
func TestFailureTickSetting(t *testing.T) {
	if tick, measured, err := failureTick(""); err != nil || measured || tick != electionTestTick {
		t.Errorf("unset: tick %v, measured %v, error %v; want %v, false, none", tick, measured, err, electionTestTick)
	}
	if tick, measured, err := failureTick("production"); err != nil || !measured || tick != 100*time.Millisecond {
		t.Errorf("production: tick %v, measured %v, error %v; want 100ms, true, none", tick, measured, err)
	}
	for _, bad := range []string{"fast", "Production", "100ms", " production"} {
		if _, _, err := failureTick(bad); err == nil || !strings.Contains(err.Error(), "the only value it takes") {
			t.Errorf("%q: error %v, want a refusal", bad, err)
		}
	}
}

// The saved report names the replicas' timing, which a summary of the failover checks, and
// times the lagging replica's catch-up from the kill, which the catch-up chart draws.
func TestTheReportRecordsTheTimingAndTheCatchUp(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GEODISPATCH_FAILURE_OUT", dir)
	kill := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	rec := failureRecord{restarted: kill.Add(-700 * time.Millisecond), sent: kill.Add(-40 * time.Millisecond), answered: kill.Add(-5 * time.Millisecond),
		installs:      []history.Line{{At: kill.Add(-600 * time.Millisecond), Replica: 2, Kind: history.Install, N: 2060}},
		snapshotEvery: 20, keepEntries: 100, dataFS: "ext4"}
	saveReport(t, "leader killed", history.Run{KilledAt: kill}, history.Report{}, 100*time.Millisecond, rec)
	b, err := os.ReadFile(filepath.Join(dir, "leader-killed.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Tick                       string
		ElectionTicks              int
		SnapshotEvery, KeepEntries int
		TryTimeoutMs               float64
		DataFS                     string
		CatchUp                    struct {
			RestartedMs, SentMs, AnsweredMs float64
			Installs                        []struct {
				AtMs  float64
				Index uint64
			}
		}
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Tick != "100ms" || got.ElectionTicks != raftnode.DefaultElectionTicks {
		t.Errorf("the report gives tick %q and %d election ticks, want 100ms and %d", got.Tick, got.ElectionTicks, raftnode.DefaultElectionTicks)
	}
	if got.SnapshotEvery != 20 || got.KeepEntries != 100 || got.TryTimeoutMs != 300 || got.DataFS != "ext4" {
		t.Errorf("the report gives snapshots every %d entries, %d kept, tries of %v ms, data on %q; want 20, 100, 300, ext4",
			got.SnapshotEvery, got.KeepEntries, got.TryTimeoutMs, got.DataFS)
	}
	c := got.CatchUp
	if c.RestartedMs != -700 || c.SentMs != -40 || c.AnsweredMs != -5 || len(c.Installs) != 1 || c.Installs[0].AtMs != -600 || c.Installs[0].Index != 2060 {
		t.Errorf("the report's catch-up is %+v, want restarted at -700 ms, sent at -40 ms, answered at -5 ms, one install at -600 ms of index 2060", c)
	}
}

// An install is placed by its wall-clock interval from the restart, added to the restart's
// time from the kill: a restart whose wall time disagrees with its time from the kill (as
// after a step of the wall clock before the restart) moves no install.
func TestAnInstallIsPlacedFromTheRestart(t *testing.T) {
	wall := time.Date(2027, 1, 1, 11, 0, 0, 0, time.UTC) // an hour from any kill time
	if got := installAt(-700, wall, wall.Add(100*time.Millisecond)); got != -600 {
		t.Errorf("an install 100 ms after a restart at -700 ms is placed at %v ms, want -600", got)
	}
}

// lines reads the lines the checks need from every replica's output so far.
func lines(t *testing.T, rs []*replica) []history.Line {
	t.Helper()
	var all []history.Line
	for _, r := range rs {
		ls, err := history.ParseLog(r.out.String(), time.Local)
		if err != nil {
			t.Fatalf("replica %d's log: %v", r.id, err)
		}
		all = append(all, ls...)
	}
	return all
}

// leaderNow is the replica with the highest term among every leadership line so far.
func leaderNow(t *testing.T, rs []*replica) (id, term uint64) {
	t.Helper()
	for _, l := range lines(t, rs) {
		if l.Kind == history.Leader && l.N > term {
			id, term = l.Replica, l.N
		}
	}
	return id, term
}

// productionTicks gives a replica the production election timeout, in place of the test
// replicas' 50 ticks (replica.start), for the two tests about elections here: the
// failure test measures a failover, and TestStepDownIsLogged a CheckQuorum step-down,
// both counted in election timeouts. They keep production's 10 ticks, at the tick of the
// tests about elections (electionTestTick), as internal/raftnode's do, so that the worst
// stall seen on CI can't end a leadership on its own (#42).
var productionTicks = electionFlags(electionTestTick)

// electionFlags runs a replica at production's election timeout, counted in ticks of tick.
func electionFlags(tick time.Duration) []string {
	return []string{"-election-ticks", fmt.Sprint(raftnode.DefaultElectionTicks), "-tick", tick.String()}
}

// afterKill is how long the failure test keeps its load on after it kills the leader:
// two of the longest election timeouts (twice ElectionTicks ticks each), so that a split
// vote, which takes another election, still ends in time; one stall as long as the worst
// seen on CI (worstStall) on the way; then the 2 s the test gives the clients to have a
// write answered by the new leader. At electionTestTick that is 12.9 s, and at
// production's 100 ms tick 6.9 s. A shorter wait would let a correct run fail with a
// client that had no write answered after the kill.
func afterKill(tick time.Duration) time.Duration {
	return 2*(2*raftnode.DefaultElectionTicks*tick) + worstStall + 2*time.Second
}

// requireProductionTicks fails the test unless each replica says, as it starts, that it
// runs at the production election timeout, counted in ticks of tick. A test calls it
// after every start: a restarted replica's output is that of its new start.
func requireProductionTicks(t *testing.T, rs []*replica, tick time.Duration) {
	t.Helper()
	want := fmt.Sprintf(" tick=%v election-ticks=%d\n", tick, raftnode.DefaultElectionTicks)
	for _, r := range rs {
		waitFor(t, fmt.Sprintf("replica %d's start line", r.id), 15*time.Second, func() bool { return strings.Contains(r.out.String(), "assignd: id=") })
		if !strings.Contains(r.out.String(), want) {
			t.Fatalf("a test about elections runs replica %d at another timing than the production %d ticks at the %v tick; its output:\n%s",
				r.id, raftnode.DefaultElectionTicks, tick, lastLines(r.out.String(), dumpLines))
		}
	}
}

func waitFor(t *testing.T, what string, within time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %v", what, within)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// shard is the replicas' clients. Each test client sends its calls to one replica, and
// moves to the next when a call's outcome is unknown or refused for want of a leader;
// each keeps its own place, so one client's retries don't move another.
type shard struct {
	cs   []geov1.AssignmentServiceClient
	reqs sync.Map // idempotency key -> *geov1.AssignRequest, to send each again as it was

	paused   atomic.Bool  // set: clients make no new call
	inFlight atomic.Int64 // calls started and not yet ended
}

// tryTimeout bounds each try of a call. It is short, so that a try sent to the killed
// leader, or caught in the election, is given up and sent elsewhere soon after the new
// leader is there, and the outage measured is the shard's, not the client's wait.
const tryTimeout = 300 * time.Millisecond

// outcome sorts an error from a call: nil is OK; UNAVAILABLE, DEADLINE_EXCEEDED and
// CANCELED leave the outcome open; anything else is a refusal. UNKNOWN is one too: the
// replica never sends it, so it means something the test does not expect.
func outcome(err error) history.Outcome {
	switch status.Code(err) {
	case codes.OK:
		return history.OK
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled:
		return history.Unknown
	default:
		return history.Failed
	}
}

func resultOp(op history.Op, res *geov1.AssignmentResult) history.Op {
	op.Code = strings.TrimPrefix(res.GetCode().String(), "RESULT_CODE_")
	op.AssignmentID = res.GetAssignment().GetId()
	op.Token = res.GetAssignment().GetFencingToken()
	op.Retried = res.GetRetried()
	op.Current = res.GetCurrent().GetId()
	op.CurrentState = strings.TrimPrefix(res.GetCurrent().GetState().String(), "ASSIGNMENT_STATE_")
	return op
}

// cycle runs one client: on its own vehicle, assign then complete, again and again,
// until stop is closed. A call whose outcome is unknown is sent again with the same
// idempotency key until it has a result; a call refused with an error stops the client
// (the checks report it).
func cycle(s *shard, rec *history.Recorder, client int, vehicle string, version uint64, stop <-chan struct{}) {
	n := 0
	next := client // the replica this client sends to
	call := func(kind, key string, f func(ctx context.Context, c geov1.AssignmentServiceClient) (*geov1.AssignmentResult, error)) *geov1.AssignmentResult {
		for {
			select {
			case <-stop:
				return nil
			default:
			}
			if s.paused.Load() {
				time.Sleep(5 * time.Millisecond)
				continue
			}
			s.inFlight.Add(1)
			op := history.Op{Client: client, Kind: kind, Vehicle: vehicle, Key: key, Start: time.Now()}
			ctx, cancel := context.WithTimeout(context.Background(), tryTimeout)
			res, err := f(ctx, s.cs[next%len(s.cs)])
			cancel()
			op.End, op.Outcome = time.Now(), outcome(err)
			s.inFlight.Add(-1)
			if err == nil {
				op = resultOp(op, res)
			}
			rec.Add(op)
			if err == nil {
				return res
			}
			if op.Outcome == history.Failed {
				return nil
			}
			next++
			time.Sleep(10 * time.Millisecond)
		}
	}
	for {
		n++
		key := fmt.Sprintf("c%d-a%d", client, n)
		req := &geov1.AssignRequest{VehicleId: vehicle, ExpectedVersion: version, RiderId: fmt.Sprintf("r%d", client), IdempotencyKey: key}
		s.reqs.Store(key, req)
		res := call("assign", key, func(ctx context.Context, c geov1.AssignmentServiceClient) (*geov1.AssignmentResult, error) {
			r, err := c.Assign(ctx, req)
			return r.GetResult(), err
		})
		if res == nil {
			return
		}
		if v := res.GetVehicleVersion(); v != 0 {
			version = v
		}
		if res.GetCode() != geov1.ResultCode_RESULT_CODE_OK {
			continue // a conflict: the version is now the vehicle's, try again
		}
		a := res.GetAssignment()
		ckey := fmt.Sprintf("c%d-c%d", client, n)
		res = call("complete", ckey, func(ctx context.Context, c geov1.AssignmentServiceClient) (*geov1.AssignmentResult, error) {
			r, err := c.Complete(ctx, &geov1.CompleteRequest{AssignmentId: a.GetId(), FencingToken: a.GetFencingToken(), IdempotencyKey: ckey})
			return r.GetResult(), err
		})
		if res == nil {
			return
		}
		if v := res.GetVehicleVersion(); v != 0 {
			version = v
		}
	}
}

// runFailure runs the test once and returns what the checks need. The order: a
// follower stops; under load, the leader compacts its log; the follower restarts and
// must catch up from a snapshot while the leader still runs. Then, with all three
// replicas running, the leader is killed, and the load goes on: the time to the first
// answered write is the failover. Last, the lagging replica is made to serve the
// read-back.
// lagWrites is how many writes are answered while a follower is stopped. The
// leader's appends to it are not all lost: the transport queues messages for a peer
// that is down (up to 1,024) and Raft keeps up to 256 appends in flight, so after the
// restart the queued ones arrive, in order. Each holds at most the entries proposed
// since the one before: with the four clients, each with one call open, and the
// leader's lease expiry, at most 5. So they reach at most 256 * 5 = 1,280 entries past
// the replica's last, and with 2,000 writes answered, each an entry, the leader's log
// starts (100 kept, a snapshot every 20) well past that: the replica must install a
// snapshot. (Waiting 1.5 s, and then for 300 writes, was too few: the queued appends
// covered the gap, the replica caught up without a snapshot, and the test stopped
// waiting for one.)
const lagWrites = 2000

// dumpLines is how much of each replica's output a failed run prints.
const dumpLines = 400

// reported are the lines of a replica's output that every run reports, the last
// reportLines of them (a failure is at the end): its terms and leaders, snapshots
// installed, the trouble it logs, and its status line each second (watch.go); and from
// Raft's own log, its states, elections, the votes it was asked for and how it answered,
// and dropped proposals.
var reported = regexp.MustCompile(`is at term|is the leader|no longer the leader|installed a snapshot|dropped a proposal|log write and sync took|between two ticks| status: |became |starting a new election|ignored Msg|cast Msg|rejected Msg|dropping proposal`)

const reportLines = 400

// report is the replica's reported lines, from each of its starts (the killed leader's
// account before the kill is in an earlier start's output), the last reportLines of each,
// each line after "start <n>: ".
func (r *replica) report() []string {
	var out []string
	for i, b := range append(slices.Clone(r.past), r.out) {
		if b == nil {
			continue
		}
		var ls []string
		for _, l := range strings.Split(b.String(), "\n") {
			if reported.MatchString(l) {
				ls = append(ls, l)
			}
		}
		for _, l := range ls[max(0, len(ls)-reportLines):] {
			out = append(out, fmt.Sprintf("start %d: %s", i+1, l))
		}
	}
	return out
}

// lastLines returns the last n lines of s.
func lastLines(s string, n int) string {
	lines := strings.SplitAfter(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "")
}

// answered counts the operations the shard answered.
func answered(rec *history.Recorder) int {
	n := 0
	for _, op := range rec.Ops() {
		if op.Outcome == history.OK {
			n++
		}
	}
	return n
}

// failureRecord is what a run's saved report needs beside the run itself. The lagging
// replica's catch-up, for the snapshot catch-up chart: when it restarted, the snapshots
// it said it installed up to its first answered write, when the test sent that write
// (it waits 500 ms after it sees the first install), and when the write was answered,
// which it is only once the replica has caught up: so the answer bounds the catch-up's
// end from above, and the test does not measure that end more closely. And the run's
// settings: the snapshot settings, the try timeout, and the file system the replicas'
// data was on.
type failureRecord struct {
	restarted, sent, answered  time.Time
	installs                   []history.Line
	snapshotEvery, keepEntries int
	dataFS                     string
}

// installsUpTo is the Install lines logged after restarted and no later than answered:
// the snapshots a restarted replica installed to catch up, and not those of later on.
func installsUpTo(ls []history.Line, restarted, answered time.Time) []history.Line {
	var out []history.Line
	for _, l := range ls {
		if l.Kind == history.Install && l.At.After(restarted) && !l.At.After(answered) {
			out = append(out, l)
		}
	}
	return out
}

// The catch-up keeps only the installs between the restart and the first answer.
func TestTheCatchUpKeepsOnlyItsInstalls(t *testing.T) {
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	ls := []history.Line{
		{At: at(-50), Kind: history.Install, N: 1}, // before the restart: its start before
		{At: at(100), Kind: history.Leader, N: 2},  // not an install
		{At: at(200), Kind: history.Install, N: 3}, // the catch-up's
		{At: at(500), Kind: history.Install, N: 4}, // at the answer: still the catch-up's
		{At: at(900), Kind: history.Install, N: 5}, // after the answer: later on
	}
	got := installsUpTo(ls, at(0), at(500))
	if len(got) != 2 || got[0].N != 3 || got[1].N != 4 {
		t.Errorf("the catch-up's installs are %+v, want those of index 3 and 4", got)
	}
}

// fsName names a file system by its statfs(2) magic number, for the report.
func fsName(magic uint32) string {
	if name, ok := notLocal[magic]; ok {
		return name
	}
	if name, ok := map[uint32]string{0xef53: "ext4", 0x9123683e: "btrfs", 0x58465342: "XFS", 0x794c7630: "overlayfs", 0x2fc12fc1: "ZFS", 0xf2f52010: "F2FS"}[magic]; ok {
		return name
	}
	return fmt.Sprintf("file system 0x%x", magic)
}

func runFailure(t *testing.T, mode failureMode, tick time.Duration) (history.Run, failureRecord) {
	const clients = 4
	snapEvery := "20"
	if mode.noSnapshots {
		snapEvery = "1000000"
	}
	// The leader keeps 100 entries before each snapshot, and the lagging replica stays
	// stopped until lagWrites writes are answered (see lagWrites), so it must install a
	// snapshot; it then has a little time to take the entries after it before the next
	// one. (With 5 kept, under -race on 2 CPUs, it installed snapshot after snapshot, 52
	// in 15 s, and never caught up.)
	// -raft-log adds etcd Raft's own log (elections, votes, and why each proposal was
	// dropped) to each replica's output, which a failure prints. The replicas run at the
	// production election timeout, at tick (failureTick): what this test measures is a
	// failover.
	const keepEntries = 100
	flags := append([]string{"-snapshot-every", snapEvery, "-keep-entries", fmt.Sprint(keepEntries), "-raft-log"}, electionFlags(tick)...)
	rs := group(t, 3)
	t.Cleanup(func() {
		// Passed or failed, each replica's own account of its leaders, elections, drops,
		// slow log writes and late ticks, which CI's testgate prints (report lines).
		for _, r := range rs {
			for _, l := range r.report() {
				t.Logf("report: replica %d, %s", r.id, l)
			}
		}
		if t.Failed() {
			for _, r := range rs {
				t.Logf("replica %d's output since its last start, the last %d lines:\n%s", r.id, dumpLines, lastLines(r.out.String(), dumpLines))
			}
		}
	})
	for _, r := range rs {
		r.start(t, append([]string{"-new"}, flags...)...)
	}
	requireProductionTicks(t, rs, tick)
	waitFor(t, "a leader", 15*time.Second, func() bool { id, _ := leaderNow(t, rs); return id != 0 })
	s := &shard{}
	for _, r := range rs {
		s.cs = append(s.cs, r.client(t))
	}

	// The vehicles, one per client.
	versions := make([]uint64, clients)
	for i := range clients {
		upd := retry(t, func(ctx context.Context) (*geov1.UpdateVehicleResponse, error) {
			return s.cs[i%len(s.cs)].UpdateVehicle(ctx, &geov1.UpdateVehicleRequest{VehicleId: fmt.Sprintf("v%d", i), Seq: 1, Status: geov1.SelfStatus_SELF_STATUS_AVAILABLE})
		})
		if upd.GetResult().GetCode() != geov1.ResultCode_RESULT_CODE_OK {
			t.Fatalf("registering vehicle %d: %v", i, upd)
		}
		versions[i] = upd.GetResult().GetVehicleVersion()
	}

	// A follower stops: it will lag behind.
	lead, _ := leaderNow(t, rs)
	var lag *replica
	for _, r := range rs {
		if r.id != lead && lag == nil {
			lag = r
		}
	}
	if err := lag.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		lag.failedKill(t, err)
	}
	lag.wait(t, 15*time.Second)

	rec := &history.Recorder{}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cycle(s, rec, i, fmt.Sprintf("v%d", i), versions[i], stop)
		}()
	}
	defer func() {
		select {
		case <-stop:
		default:
			close(stop)
		}
		wg.Wait()
	}()

	// Under load, the leader snapshots and compacts; then the follower restarts, far
	// behind, and catches up while the leader runs. It stays stopped for a count of
	// answered writes, not a time, so that the snapshot is needed however fast the
	// machine is.
	stoppedAt := time.Now()
	waitFor(t, fmt.Sprintf("%d writes answered while a follower is stopped", lagWrites), 60*time.Second, func() bool {
		return answered(rec) >= lagWrites
	})
	t.Logf("the follower restarts after %d writes were answered, %v after it stopped", answered(rec), time.Since(stoppedAt).Round(time.Millisecond))
	lagRestarted := time.Now()
	lag.start(t, flags...)
	requireProductionTicks(t, []*replica{lag}, tick) // it takes part in the election after the kill
	installed := func() int { return strings.Count(lag.out.String(), "installed a snapshot at index") }
	if mode.noSnapshots {
		time.Sleep(2 * time.Second)
	} else {
		waitFor(t, "the lagging replica's snapshot", 20*time.Second, func() bool { return installed() > 0 })
	}
	time.Sleep(500 * time.Millisecond)
	// The lagging replica has caught up: it answers a write, which it does only once it
	// has applied that write's entry, and every entry before it, on its own state. A try
	// whose outcome is unknown (its time ran out, or the replica installed a snapshot
	// while it waited) is sent again, the same write; that one may then find the first
	// applied (STALE_SEQ), which counts only after such a try.
	lagSent, lagAnswered := time.Now(), time.Time{}
	lagClient := lag.client(t)
	spareReq := &geov1.UpdateVehicleRequest{VehicleId: "spare", Seq: 1, Status: geov1.SelfStatus_SELF_STATUS_AVAILABLE}
	unknown := 0
	for deadline := time.Now().Add(20 * time.Second); ; {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		spare, err := lagClient.UpdateVehicle(ctx, spareReq)
		cancel()
		if err == nil {
			code := spare.GetResult().GetCode()
			if code == geov1.ResultCode_RESULT_CODE_OK || code == geov1.ResultCode_RESULT_CODE_STALE_SEQ && unknown > 0 {
				lagAnswered = time.Now()
				break
			}
			t.Fatalf("the lagging replica's write before the kill, after %d tries with an unknown outcome: %v", unknown, spare)
		}
		if outcome(err) != history.Unknown || time.Now().After(deadline) {
			t.Fatalf("the lagging replica's write before the kill, after %d tries with an unknown outcome: %v", unknown, err)
		}
		unknown++
		time.Sleep(50 * time.Millisecond)
	}

	// All three run. The leader is killed: in the known-bad run, the follower that
	// did not lag instead.
	run := history.Run{Lagging: lag.id}
	run.LeaderAtKill, run.TermAtKill = leaderNow(t, rs)
	if run.LeaderAtKill == 0 || run.LeaderAtKill == lag.id {
		t.Fatalf("before the kill, replica %d leads: the run needs a leader other than the lagging replica %d", run.LeaderAtKill, lag.id)
	}
	victim := rs[run.LeaderAtKill-1]
	if mode.killFollower {
		for _, r := range rs {
			if r != lag && r.id != run.LeaderAtKill {
				victim = r
			}
		}
	}
	if mode.idleAtKill {
		// The known-bad run: no call in flight, and none answered for well over the
		// load window, when the leader is killed.
		s.paused.Store(true)
		waitFor(t, "the clients to pause", 5*time.Second, func() bool { return s.inFlight.Load() == 0 })
		time.Sleep(2 * history.LoadWindow)
	}
	if err := victim.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		victim.failedKill(t, err)
	}
	// Taken after the signal: once it is sent, the process does not run again, so no
	// write it answers can end the outage.
	run.Killed, run.KilledAt = victim.id, time.Now()
	victim.wait(t, 5*time.Second)
	if mode.idleAtKill {
		time.Sleep(history.LoadWindow)
		s.paused.Store(false)
	}
	time.Sleep(afterKill(tick))
	close(stop)
	wg.Wait()
	// The log lines are read only now: a line logged just before the kill may still have
	// been on its way through the pipe at the kill. The victim's output is complete once
	// it has exited, and the others have had seconds to arrive. The leader at the kill
	// is read again from them: if a newer one shows up, the run is judged against it,
	// and the check that the leader was killed fails.
	run.FromLogs(lines(t, rs), lagRestarted)
	run.Ops = rec.Ops()

	// The lagging replica now serves the read-back. The third replica is killed, and the
	// killed one comes back from its disk. Every write committed after the kill was on
	// both replicas left, so only the lagging one holds them all, and it must win the
	// election; every acknowledged assign is then sent again and applied on the state it
	// built from its snapshot.
	var third *replica
	for _, r := range rs {
		if r != lag && r != victim {
			third = r
		}
	}
	if err := third.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		third.failedKill(t, err)
	}
	third.wait(t, 5*time.Second)
	victim.start(t, flags...)
	requireProductionTicks(t, []*replica{victim}, tick)

	// Every acknowledged assignment, sent again with its key, to the lagging replica
	// only: a replica answers with the result of applying the command on its own state
	// machine, so these answers come from the state it built from its snapshot.
	run.ReadBack = map[string]history.Op{}
	for _, op := range run.Ops {
		if !op.Acknowledged() {
			continue
		}
		v, _ := s.reqs.Load(op.Key)
		req := v.(*geov1.AssignRequest)
		res := retry(t, func(ctx context.Context) (*geov1.AssignResponse, error) { return lagClient.Assign(ctx, req) })
		run.ReadBack[op.Key] = resultOp(history.Op{Kind: "assign", Key: op.Key, Outcome: history.OK}, res.GetResult())
	}
	// Who served it: the highest term logged by the two replicas running. The lagging
	// replica may have led since the kill without logging again, so this is taken over
	// every line, once the read-back has been answered.
	run.ReadBackLeader, _ = leaderNow(t, []*replica{lag, victim})
	fr := failureRecord{restarted: lagRestarted, sent: lagSent, answered: lagAnswered,
		installs: installsUpTo(lines(t, []*replica{lag}), lagRestarted, lagAnswered), keepEntries: keepEntries}
	fr.snapshotEvery, _ = strconv.Atoi(snapEvery)
	fr.dataFS = "unknown"
	if magic, err := fsType(lag.data); err == nil {
		fr.dataFS = fsName(magic)
	}
	return run, fr
}

// saveReport writes the run's summary where GEODISPATCH_FAILURE_OUT names, if set: the
// evidence of a run.
func saveReport(t *testing.T, name string, run history.Run, rep history.Report, tick time.Duration, rec failureRecord) {
	dir := os.Getenv("GEODISPATCH_FAILURE_OUT")
	if dir == "" {
		return
	}
	resumeMs := map[int]float64{}
	for c, d := range rep.Resume {
		resumeMs[c] = float64(d) / 1e6
	}
	// The lagging replica's catch-up, in milliseconds from the kill (so before it, below
	// zero): its restart, each snapshot it installed up to its first answered write, when
	// that write was sent, and when it was answered (failureRecord).
	type install struct {
		AtMs  float64
		Index uint64
	}
	ms := func(at time.Time) float64 { return float64(at.Sub(run.KilledAt).Microseconds()) / 1000 }
	// The installs' times come from the replica's log, which has the wall clock only, so
	// each is placed from the restart (installAt), to keep every mark, like the calls in
	// the CSV, on the test's monotonic clock.
	catch := struct {
		RestartedMs, SentMs, AnsweredMs float64
		Installs                        []install
	}{RestartedMs: ms(rec.restarted), SentMs: ms(rec.sent), AnsweredMs: ms(rec.answered), Installs: []install{}}
	for _, l := range rec.installs {
		catch.Installs = append(catch.Installs, install{installAt(ms(rec.restarted), rec.restarted, l.At), l.N})
	}
	// Tick and ElectionTicks are the replicas' timing, which a summary of the failover
	// checks: only a run at production's counts as a measurement. The settings after them
	// are for the charts' captions, which take every number from the saved report.
	b, err := json.MarshalIndent(struct {
		Name                        string
		Tick                        string
		ElectionTicks               int
		SnapshotEvery, KeepEntries  int
		TryTimeoutMs                float64
		DataFS                      string
		Killed, LeaderAtKill        uint64
		TermAtKill                  uint64
		LeaderAfter, TermAfter      uint64
		Lagging                     uint64
		LaggingInstalls             int
		Report                      history.Report
		ElectionMs, FirstAnsweredMs float64
		UnavailableMs, LongestGapMs float64
		ResumeMs                    map[int]float64
		CatchUp                     any
	}{name, tick.String(), raftnode.DefaultElectionTicks, rec.snapshotEvery, rec.keepEntries, float64(tryTimeout) / 1e6, rec.dataFS, run.Killed, run.LeaderAtKill, run.TermAtKill, run.LeaderAfter, run.TermAfter, run.Lagging, run.LaggingInstalls, rep,
		float64(rep.Election) / 1e6, float64(rep.FirstAnswered) / 1e6, float64(rep.Unavailable) / 1e6, float64(rep.LongestGap) / 1e6, resumeMs, catch}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, strings.NewReplacer(" ", "-", ":", "").Replace(name))
	if err := os.WriteFile(base+".json", b, 0o644); err != nil {
		t.Fatal(err)
	}
	// Every operation, in milliseconds from the kill: what a failover chart is drawn from.
	var csv strings.Builder
	csv.WriteString("client,kind,key,start_ms,end_ms,outcome,code\n")
	for _, op := range run.Ops {
		fmt.Fprintf(&csv, "%d,%s,%s,%.3f,%.3f,%d,%s\n", op.Client, op.Kind, op.Key, ms(op.Start), ms(op.End), op.Outcome, op.Code)
	}
	if err := os.WriteFile(base+".csv", []byte(csv.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// installAt places an install, logged at the wall time at, in milliseconds from the kill:
// the restart's time from the kill (restartedMs, by the test's monotonic clock) plus the
// install's wall-clock interval from the restart (Round(0) drops the restart's monotonic
// reading). Only a step of the wall clock between the restart and the install moves it.
func installAt(restartedMs float64, restarted, at time.Time) float64 {
	return restartedMs + float64(at.Sub(restarted.Round(0)).Microseconds())/1000
}

// -raft-log adds etcd Raft's own log to the replica's output, each line naming the
// replica; without it, there is none.
func TestRaftLogIsWrittenOnlyWhenAsked(t *testing.T) {
	rs := group(t, 3)
	rs[0].start(t, "-new", "-raft-log")
	for _, r := range rs[1:] {
		r.start(t, "-new")
	}
	waitFor(t, "a leader", 15*time.Second, func() bool { id, _ := leaderNow(t, rs); return id != 0 })
	asked := fmt.Sprintf("raft %d: ", rs[0].id)
	waitFor(t, "Raft's own log in the output of the replica started with -raft-log", 10*time.Second, func() bool {
		for _, l := range strings.Split(rs[0].out.String(), "\n") {
			if strings.Contains(l, asked) && strings.Contains(l, "became ") {
				return true
			}
		}
		return false
	})
	// It also writes a status line each second: its state and both links. A link carries
	// traffic both ways only if one end leads (a follower sends nothing to the other
	// follower outside an election), so the link to the leader must be up and used both
	// ways, and both links if this replica leads.
	statusRe := regexp.MustCompile(fmt.Sprintf(`replica %d status: lead ([1-9][0-9]*), term [1-9][0-9]*, .*; peer ([0-9]+): received ([0-9]+), ([A-Z_]+), queued [0-9]+, lost [0-9]+, sent ([0-9]+), broken [0-9]+; peer ([0-9]+): received ([0-9]+), ([A-Z_]+), queued [0-9]+, lost [0-9]+, sent ([0-9]+), broken [0-9]+$`, rs[0].id))
	used := func(received, conn, sent string) bool { return received != "0" && conn == "READY" && sent != "0" }
	self := strconv.FormatUint(rs[0].id, 10)
	var last string
	deadline := time.Now().Add(10 * time.Second)
	for found := false; !found; time.Sleep(20 * time.Millisecond) {
		for _, l := range strings.Split(rs[0].out.String(), "\n") {
			if strings.Contains(l, " status: ") {
				last = l
			}
			m := statusRe.FindStringSubmatch(l)
			if m == nil {
				continue
			}
			lead, a, b := m[1], used(m[3], m[4], m[5]), used(m[7], m[8], m[9])
			if lead == self && a && b || m[2] == lead && a || m[6] == lead && b {
				found = true
				break
			}
		}
		if !found && time.Now().After(deadline) {
			t.Fatalf("no status line within 10s with the link to the leader up and used both ways (both links, if it leads); the last status line: %q", last)
		}
	}
	for _, r := range rs[1:] {
		if out := r.out.String(); strings.Contains(out, fmt.Sprintf("raft %d: ", r.id)) || strings.Contains(out, "became ") || strings.Contains(out, " status: ") {
			t.Errorf("replica %d, started without -raft-log, wrote Raft's own log or status lines:\n%s", r.id, out)
		}
	}
}

// The failure test relies on the step-down line: a leader that loses its majority
// (CheckQuorum) must log that it stopped leading. Both followers are killed, and the
// leader must say so within a few election timeouts.
func TestStepDownIsLogged(t *testing.T) {
	rs := group(t, 3)
	for _, r := range rs {
		r.start(t, append([]string{"-new"}, productionTicks...)...)
	}
	requireProductionTicks(t, rs, electionTestTick)
	waitFor(t, "a leader", 15*time.Second, func() bool { id, _ := leaderNow(t, rs); return id != 0 })
	lead, term := leaderNow(t, rs)
	before := time.Now()
	for _, r := range rs {
		if r.id != lead {
			if err := r.cmd.Process.Signal(syscall.SIGKILL); err != nil {
				r.failedKill(t, err)
			}
			r.wait(t, 5*time.Second)
		}
	}
	waitFor(t, "the leader's step-down line", 10*time.Second, func() bool {
		for _, l := range lines(t, rs[lead-1:lead]) {
			if l.Kind == history.StepDown && l.Replica == lead && l.N >= term && l.At.After(before) {
				return true
			}
		}
		return false
	})
}

// The report covers every start of a replica, so a passing run still shows the killed
// leader's account before the kill: only reported lines, the last reportLines of each
// start, in order.
func TestTheReportCoversEveryStart(t *testing.T) {
	buf := func(s string) *syncBuffer { b := &syncBuffer{}; _, _ = b.Write([]byte(s)); return b }
	var many strings.Builder
	for i := range reportLines + 5 {
		fmt.Fprintf(&many, "assignd 1: replica 1 is at term %d\n", i)
	}
	r := &replica{id: 1, past: []*syncBuffer{buf("assignd 1: replica 1 is at term 2\nassignd 1: noise\n"), buf(many.String())},
		out: buf("assignd 1: replica 1 is at term 9\n")}
	got := r.report()
	if len(got) != 1+reportLines+1 {
		t.Fatalf("%d lines, want %d", len(got), 1+reportLines+1)
	}
	if got[0] != "start 1: assignd 1: replica 1 is at term 2" || got[1] != "start 2: assignd 1: replica 1 is at term 5" ||
		got[len(got)-1] != "start 3: assignd 1: replica 1 is at term 9" {
		t.Fatalf("first %q, second %q, last %q", got[0], got[1], got[len(got)-1])
	}
}

// The report keeps what each start of a real replica process printed: a replica that
// leads, is killed and is started again is reported with its leader line from both
// starts, the first labelled 1.
func TestTheReportKeepsEachStartsLines(t *testing.T) {
	r := group(t, 1)[0]
	leads := func(n int) func() bool {
		return func() bool {
			for _, l := range r.report() {
				if strings.HasPrefix(l, fmt.Sprintf("start %d: ", n)) && strings.Contains(l, "is the leader") {
					return true
				}
			}
			return false
		}
	}
	r.start(t, "-new")
	waitFor(t, "the first start's leader line", 15*time.Second, leads(1))
	if err := r.cmd.Process.Kill(); err != nil {
		r.failedKill(t, err)
	}
	select {
	case <-r.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the killed replica did not exit within 10 s")
	}
	r.start(t)
	waitFor(t, "the second start's leader line", 15*time.Second, leads(2))
	if !leads(1)() {
		t.Fatalf("the first start's lines are gone from the report: %q", r.report())
	}
	for _, l := range r.report() {
		if !strings.HasPrefix(l, "start 1: ") && !strings.HasPrefix(l, "start 2: ") {
			t.Fatalf("a line from neither start: %q", l)
		}
	}
}
