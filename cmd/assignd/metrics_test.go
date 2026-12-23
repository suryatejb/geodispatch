package main

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	geov1 "github.com/suryatejb/geodispatch/api/geodispatch/v1"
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
	t.Fatalf("no %s with labels %v in the metrics", name, want)
	return nil
}

var tookLine = regexp.MustCompile(`replica 1 took a snapshot at index [0-9]+: [0-9]+ bytes in `)

// A replica's metrics count its own work: each API call it handled, by method and
// code; each proposal it made that was answered with a result, timed within its call;
// and each snapshot it took, as its log says. Calls through another replica are not
// counted. Replica 1 serves its metrics; 30 updates go through it and 5 through
// replica 2, and every replica takes a snapshot every 20 entries.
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
	calls := histogram(t, fams, "geodispatch_rpc_duration_seconds", map[string]string{"method": geov1.AssignmentService_UpdateVehicle_FullMethodName, "code": "OK"})
	commits := histogram(t, fams, "geodispatch_commit_duration_seconds", nil)
	t.Logf("updates through replica 1: %d calls answered OK (%.1f ms in all), %d proposals committed (%.1f ms in all)",
		calls.GetSampleCount(), calls.GetSampleSum()*1e3, commits.GetSampleCount(), commits.GetSampleSum()*1e3)
	// The UpdateVehicle calls replica 1 handled, of any outcome.
	var tries uint64
	var triesSum float64
	for _, m := range fams["geodispatch_rpc_duration_seconds"].GetMetric() {
		for _, l := range m.GetLabel() {
			if l.GetName() == "method" && l.GetValue() == geov1.AssignmentService_UpdateVehicle_FullMethodName {
				tries += m.GetHistogram().GetSampleCount()
				triesSum += m.GetHistogram().GetSampleSum()
			}
		}
	}
	// Each of the 30 updates was answered OK, and a try the client gave up on can still
	// have been answered OK by the replica, so: at least 30 answered OK, and no more calls
	// than the tries sent. In a run without retries, that is exactly 30.
	if ok := calls.GetSampleCount(); ok < 30 || ok > tries || tries > uint64(sent) {
		t.Errorf("replica 1 counted %d UpdateVehicle calls answered OK and %d in all; 30 went through it in %d tries (and 5 through replica 2)", ok, tries, sent)
	}
	// Every proposal here comes from an update (the leader's Expire commands are not
	// proposed through Propose), and a call answered OK had its proposal answered with a
	// result: one commit for each call answered OK, at most one for each call, each
	// timed within its call.
	if c := commits.GetSampleCount(); c < calls.GetSampleCount() || c > tries {
		t.Errorf("replica 1 counted %d commits for %d updates answered OK, of %d tried", c, calls.GetSampleCount(), tries)
	}
	if commits.GetSampleSum() <= 0 || commits.GetSampleSum() > triesSum {
		t.Errorf("the commits took %v s in all, the calls they were made in %v s: a commit is timed within its call", commits.GetSampleSum(), triesSum)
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
