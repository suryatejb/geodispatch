package main

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	geov1 "github.com/suryatejb/geodispatch/api/geodispatch/v1"
	"github.com/suryatejb/geodispatch/internal/loadgen"
	"github.com/suryatejb/geodispatch/internal/raftnode"
)

// scrape reads a replica's /metrics.
func scrape(t *testing.T, addr string) map[string]*dto.MetricFamily {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics: %s", resp.Status)
	}
	parser := expfmt.NewTextParser(model.UTF8Validation)
	fams, err := parser.TextToMetricFamilies(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return fams
}

// histogram returns the histogram of fams' family name whose labels include want.
func histogram(t *testing.T, fams map[string]*dto.MetricFamily, name string, want map[string]string) *dto.Histogram {
	t.Helper()
	h := findHistogram(fams, name, want)
	if h == nil {
		t.Fatalf("no %s with labels %v in the metrics", name, want)
	}
	return h
}

// findHistogram is histogram, with nil for none.
func findHistogram(fams map[string]*dto.MetricFamily, name string, want map[string]string) *dto.Histogram {
	for _, m := range fams[name].GetMetric() {
		ok := true
		for k, v := range want {
			found := false
			for _, l := range m.GetLabel() {
				found = found || (l.GetName() == k && l.GetValue() == v)
			}
			ok = ok && found
		}
		if ok {
			return m.GetHistogram()
		}
	}
	return nil
}

var tookLine = regexp.MustCompile(`replica 1 took a snapshot at index [0-9]+: [0-9]+ bytes in `)

// counts are a replica's UpdateVehicle calls (answered OK, and of any outcome) and its
// commits, each with their time in seconds.
type counts struct {
	ok, all, commits         uint64
	okSum, allSum, commitSum float64
}

var updateOK = map[string]string{"method": geov1.AssignmentService_UpdateVehicle_FullMethodName, "code": "OK"}

func updateCounts(t *testing.T, fams map[string]*dto.MetricFamily) counts {
	t.Helper()
	histogram(t, fams, "geodispatch_rpc_duration_seconds", updateOK)
	histogram(t, fams, "geodispatch_commit_duration_seconds", nil)
	c, _ := countsOf(fams)
	return c
}

// settledCounts reads addr's metrics until an UpdateVehicle call answered OK is counted
// and two reads 50 ms apart agree, for up to 5 s. gRPC records a call's end after it
// has sent the response, so a client can have its answer before the replica counts the
// call. This is a heuristic: an end recorded more than 50 ms after its response is not
// ruled out. Counts that never agree within the 5 s fail the test.
func settledCounts(t *testing.T, addr string) counts {
	t.Helper()
	var last *counts
	deadline := time.Now().Add(5 * time.Second)
	for {
		fams := scrape(t, addr)
		c, ok := countsOf(fams)
		if ok && last != nil && *last == c {
			return updateCounts(t, fams)
		}
		if time.Now().After(deadline) {
			if ok {
				t.Fatalf("the metrics did not settle within 5 s: the last read gave %+v", c)
			}
			return updateCounts(t, fams) // fails the test: a series is missing
		}
		if ok {
			last = &c
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// countsOf is updateCounts, with false if fams has no UpdateVehicle call answered OK
// or no commit histogram.
func countsOf(fams map[string]*dto.MetricFamily) (counts, bool) {
	calls := findHistogram(fams, "geodispatch_rpc_duration_seconds", updateOK)
	commits := findHistogram(fams, "geodispatch_commit_duration_seconds", nil)
	if calls == nil || commits == nil {
		return counts{}, false
	}
	c := counts{ok: calls.GetSampleCount(), okSum: calls.GetSampleSum(), commits: commits.GetSampleCount(), commitSum: commits.GetSampleSum()}
	for _, m := range fams["geodispatch_rpc_duration_seconds"].GetMetric() {
		for _, l := range m.GetLabel() {
			if l.GetName() == "method" && l.GetValue() == geov1.AssignmentService_UpdateVehicle_FullMethodName {
				c.all += m.GetHistogram().GetSampleCount()
				c.allSum += m.GetHistogram().GetSampleSum()
			}
		}
	}
	return c, true
}

func (c counts) minus(b counts) counts {
	return counts{ok: c.ok - b.ok, all: c.all - b.all, commits: c.commits - b.commits,
		okSum: c.okSum - b.okSum, allSum: c.allSum - b.allSum, commitSum: c.commitSum - b.commitSum}
}

// A replica's metrics count its own work: each API call it handled, by method and
// code; each proposal it made that was answered with a result, timed within its call;
// and each snapshot it took, as its log says. Calls through another replica are not
// counted. Replica 1 serves its metrics; after a warm-up update, 30 updates go through
// it and 5 through replica 2, and every replica takes a snapshot every 20 entries.
func TestMetricsCountTheReplicasOwnWork(t *testing.T) {
	rs := group(t, 3)
	metricsAddr := freeAddr(t)
	for i, r := range rs {
		args := []string{"-new", "-snapshot-every", "20", "-keep-entries", "5"}
		if i == 0 {
			args = append(args, "-metrics", metricsAddr)
		}
		r.start(t, args...)
	}
	c1, c2 := rs[0].client(t), rs[1].client(t)
	sent := 0 // the tries sent to replica 1
	update := func(c geov1.AssignmentServiceClient, v string) {
		res := retry(t, func(ctx context.Context) (*geov1.UpdateVehicleResponse, error) {
			if c == c1 {
				sent++
			}
			return c.UpdateVehicle(ctx, &geov1.UpdateVehicleRequest{VehicleId: v, Seq: 1, Status: geov1.SelfStatus_SELF_STATUS_AVAILABLE})
		})
		if res.GetResult().GetCode() != geov1.ResultCode_RESULT_CODE_OK {
			t.Fatalf("%s: %v", v, res)
		}
	}
	// A first update, until it is answered, so that the group has a leader and replica 1
	// serves; the calls and commits are counted from the read after it. (Before, a try can
	// fail without reaching replica 1's handler, and the tries sent would say little.)
	update(c1, "warm-up")
	sent = 0
	start := settledCounts(t, metricsAddr)
	for i := range 30 {
		update(c1, fmt.Sprintf("v%d", i))
	}
	for i := range 5 {
		update(c2, fmt.Sprintf("w%d", i))
	}
	// Snapshots are taken in replica 1's loop, and the leader's Expire commands (every
	// 200 ms) add entries, so one can be taken while the metrics are read: the log's
	// snapshots are counted before and after the read, and the metrics' count must lie
	// between.
	tookCount := func() int { return len(tookLine.FindAllString(rs[0].out.String(), -1)) }
	// As in settledCounts, the last update's answer can come before replica 1 counts its
	// call, and a try the client gave up on can be answered OK after it: wait, for up to
	// 5 s, until the 30 answered OK are counted and two reads 50 ms apart agree. Code
	// that counts fewer, or never settles, still fails the checks below.
	var prev *counts
	for wait := time.Now().Add(5 * time.Second); time.Now().Before(wait); time.Sleep(50 * time.Millisecond) {
		c, ok := countsOf(scrape(t, metricsAddr))
		if ok && c.minus(start).ok >= 30 && prev != nil && *prev == c {
			break
		}
		if ok {
			prev = &c
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for tookCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	before := tookCount()
	fams := scrape(t, metricsAddr)
	// A snapshot is counted before its line is written, and the line reaches the test
	// through the process's output a little later.
	time.Sleep(200 * time.Millisecond)
	after := tookCount()
	d := updateCounts(t, fams).minus(start)
	t.Logf("updates through replica 1 after the warm-up: %d calls answered OK (%.1f ms in all), %d calls in all, of %d tries sent; %d proposals committed (%.1f ms in all)",
		d.ok, d.okSum*1e3, d.all, sent, d.commits, d.commitSum*1e3)
	// Each of the 30 updates was answered OK, and a try the client gave up on can still
	// have been answered OK by the replica, so: at least 30 answered OK, and no more calls
	// in all than the tries sent. In a run without retries, that is exactly 30.
	if d.ok < 30 || d.all > uint64(sent) {
		t.Errorf("replica 1 counted %d UpdateVehicle calls answered OK and %d in all; 30 went through it in %d tries (and 5 through replica 2)", d.ok, d.all, sent)
	}
	// Every proposal here comes from an update (the leader's Expire commands are not
	// proposed through Propose), and a call answered OK had its proposal answered with a
	// result: one commit for each call answered OK, at most one for each call, each
	// timed within its call.
	if d.commits < d.ok || d.commits > d.all {
		t.Errorf("replica 1 counted %d commits for %d updates answered OK, of %d tried", d.commits, d.ok, d.all)
	}
	if d.commitSum <= 0 || d.commitSum > d.allSum {
		t.Errorf("the commits took %v s in all, the calls they were made in %v s: a commit is timed within its call", d.commitSum, d.allSum)
	}
	snaps := histogram(t, fams, "geodispatch_snapshot_duration_seconds", nil)
	var size float64
	for _, m := range fams["geodispatch_snapshot_bytes"].GetMetric() {
		size = m.GetGauge().GetValue()
	}
	n := int(snaps.GetSampleCount())
	t.Logf("snapshots: %d counted, %d to %d in the log, the last of %.0f bytes", n, before, after, size)
	if before < 1 || n < before || n > after || size <= 0 {
		t.Errorf("replica 1 counted %d snapshots (the last of %.0f bytes) and its log had %d before the read and %d after: want a count between, at least 1, and a size", n, size, before, after)
	}
}

// -metrics must name its host, as -listen must: ":port" would serve every interface.
func TestBadMetricsAddressIsRefused(t *testing.T) {
	r := group(t, 1)[0]
	r.start(t, "-new", "-metrics", ":9095")
	if code := r.wait(t, 10*time.Second); code != 1 || !strings.Contains(r.out.String(), `-metrics ":9095" is not a loopback address`) {
		t.Fatalf("exit %d, want 1 for -metrics; output:\n%s", code, r.out)
	}
}

// gauge is the value of fams' gauge name, which must be served once, without labels.
func gauge(t *testing.T, fams map[string]*dto.MetricFamily, name string) float64 {
	t.Helper()
	ms := fams[name].GetMetric()
	if len(ms) != 1 || ms[0].GetGauge() == nil {
		t.Fatalf("%s: %d series, want one gauge", name, len(ms))
	}
	return ms[0].GetGauge().GetValue()
}

// Each replica serves geodispatch_server_info, saying how it was built and started, and
// its Raft term and whether it leads: one replica leads, the others follow, all in the
// same term. The load generator's server watch reads them as it does in a measured run:
// against a steady group, its election check is done and finds no election, and it has
// the replica's own times for the calls made.
func TestMetricsServeTheRaftStateAndHowTheReplicaStarted(t *testing.T) {
	rs := group(t, 3)
	addrs := make([]string, len(rs))
	for i, r := range rs {
		addrs[i] = freeAddr(t)
		r.start(t, "-new", "-metrics", addrs[i], "-snapshot-every", "50", "-keep-entries", "7")
	}
	c := rs[0].client(t)
	update := func(v string) uint64 { // the vehicle's version after it
		res := retry(t, func(ctx context.Context) (*geov1.UpdateVehicleResponse, error) {
			return c.UpdateVehicle(ctx, &geov1.UpdateVehicleRequest{VehicleId: v, Seq: 1, Status: geov1.SelfStatus_SELF_STATUS_AVAILABLE})
		})
		if res.GetResult().GetCode() != geov1.ResultCode_RESULT_CODE_OK {
			t.Fatalf("%s: %v", v, res)
		}
		return res.GetResult().GetVehicleVersion()
	}
	update("warm-up") // the group has a leader

	for i, addr := range addrs {
		fams := scrape(t, addr)
		info := fams["geodispatch_server_info"].GetMetric()
		if len(info) != 1 || info[0].GetGauge().GetValue() != 1 {
			t.Fatalf("replica %d: %d geodispatch_server_info series, want one with value 1", i+1, len(info))
		}
		labels := map[string]string{}
		for _, l := range info[0].GetLabel() {
			labels[l.GetName()] = l.GetValue()
		}
		for k, want := range map[string]string{
			"server": "assignd", "id": fmt.Sprint(i + 1), "tick": "40ms", "election_ticks": "50", "expire_every": "200ms",
			"snapshot_every": "50", "keep_entries": "7", "faults": wantFaults, "batch": fmt.Sprint(!batchOff()),
		} {
			if labels[k] != want {
				t.Errorf("replica %d: server info %s=%q, want %q", i+1, k, labels[k], want)
			}
		}
		for _, k := range []string{"gomaxprocs", "cpus", "git_commit", "go_version"} {
			if labels[k] == "" {
				t.Errorf("replica %d: server info has no %s", i+1, k)
			}
		}
	}

	// A follower learns the leader's term from its messages, and an election (rare, but
	// possible on a loaded machine) changes both: read until one replica leads and all
	// agree on the term, for up to 10 s.
	var read []string
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		leaders, terms, wrong := 0, map[float64]bool{}, false
		read = read[:0]
		for i, addr := range addrs {
			fams := scrape(t, addr)
			term, lead := gauge(t, fams, "geodispatch_raft_term"), gauge(t, fams, "geodispatch_raft_is_leader")
			read = append(read, fmt.Sprintf("replica %d: term %v, is_leader %v", i+1, term, lead))
			terms[term] = true
			switch lead {
			case 1:
				leaders++
			case 0:
			default:
				wrong = true
			}
			wrong = wrong || term < 1
		}
		if wrong {
			t.Fatalf("a Raft gauge out of range: %s", strings.Join(read, "; "))
		}
		if leaders == 1 && len(terms) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no single leader in one term within 10 s: %s", strings.Join(read, "; "))
		}
	}
	t.Logf("Raft gauges: %s", strings.Join(read, "; "))

	// The watch's first read starts at once (from is now); the calls wait a second for it
	// to be taken, so that it counts none of them, and the second read counts them all.
	watch := loadgen.WatchServer("http://"+addrs[0]+"/metrics", time.Now())
	time.Sleep(time.Second)
	var v0 uint64
	for i := range 5 {
		if version := update(fmt.Sprintf("v%d", i)); i == 0 {
			v0 = version
		}
	}
	// One assign, as a measured run makes, of the vehicle v0, registered just above.
	req := &geov1.AssignRequest{VehicleId: "v0", ExpectedVersion: v0, RiderId: "r0", IdempotencyKey: "k0"}
	if res := retry(t, func(ctx context.Context) (*geov1.AssignResponse, error) { return c.Assign(ctx, req) }); res.GetResult().GetCode() != geov1.ResultCode_RESULT_CODE_OK {
		t.Fatalf("assign: %v", res)
	}
	time.Sleep(200 * time.Millisecond) // gRPC counts a call after its response is sent
	report, err := watch()
	if err != nil {
		t.Fatalf("the load generator could not watch replica 1: %v", err)
	}
	// What a measured run needs of the server: the election check done, no problem, the
	// replica's own description, and its times for the calls in the window, the Assign
	// among them.
	if report.RaftChecks != "done" || len(report.Problems()) != 0 || report.Info["id"] != "1" ||
		report.Times["UpdateVehicle"].Count != 5 || report.Times["Assign"].Count != 1 {
		t.Fatalf("the load generator's watch of replica 1: raft_checks %q, problems %q, info %v, call times %v; want the check done, no problem, replica 1's info, and 5 UpdateVehicle and 1 Assign counted",
			report.RaftChecks, report.Problems(), report.Info, report.Times)
	}
}

// The Raft gauges give the term and 1 or 0 for leading, from the replica's state at each
// read, and NaN for both once the replica has stopped.
func TestRaftGaugesReadTheReplica(t *testing.T) {
	var st raftnode.Status
	running := true
	reg := prometheus.NewRegistry()
	registerRaftGauges(reg, func() (raftnode.Status, bool) { return st, running })
	read := func() (term, lead float64) {
		fams, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]float64{}
		for _, f := range fams {
			got[f.GetName()] = f.GetMetric()[0].GetGauge().GetValue()
		}
		return got["geodispatch_raft_term"], got["geodispatch_raft_is_leader"]
	}
	for _, c := range []struct {
		st         raftnode.Status
		term, lead float64
	}{{raftnode.Status{Term: 4, IsLeader: true}, 4, 1}, {raftnode.Status{Term: 5, Lead: 2}, 5, 0}} {
		st = c.st
		if term, lead := read(); term != c.term || lead != c.lead {
			t.Errorf("status %+v: term %v, is_leader %v; want %v and %v", c.st, term, lead, c.term, c.lead)
		}
	}
	running = false
	if term, lead := read(); !math.IsNaN(term) || !math.IsNaN(lead) {
		t.Errorf("a stopped replica: term %v, is_leader %v; want NaN for both", term, lead)
	}
}
