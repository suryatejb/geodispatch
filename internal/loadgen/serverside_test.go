package loadgen

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/suryatejb/geodispatch/internal/server"
)

// The server's times are read twice, and only calls in between count: not the warm-up,
// not failed calls, and not another method's.
func TestWatchServerMeasuresOnlyTheWindow(t *testing.T) {
	reg := prometheus.NewRegistry()
	h := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: serverHistogram, Buckets: server.DurationBuckets(),
	}, []string{"method", "code"})
	info := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: serverInfo, Help: "x", ConstLabels: prometheus.Labels{"resolution": "8", "faults": "none"},
	})
	info.Set(1)
	applied := prometheus.NewCounter(prometheus.CounterOpts{Name: "geodispatch_updates_applied_total", Help: "x"})
	dropped := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "geodispatch_updates_dropped_total", Help: "x"}, []string{"reason"})
	reg.MustRegister(h, info, applied, dropped)
	scraped := make(chan struct{}, 2)
	metrics := promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		metrics.ServeHTTP(w, r)
		scraped <- struct{}{}
	}))
	defer srv.Close()

	updates := h.WithLabelValues("/geodispatch.v1.LocationService/UpdateLocations", "OK")
	for range 5000 {
		updates.Observe(1) // warm-up: must not count
		applied.Inc()
	}
	finish := WatchServer(srv.URL, time.Now())
	<-scraped
	for i := range 1000 {
		updates.Observe(float64(i+1) / 1000 * 0.010) // 0.01 to 10 ms
		h.WithLabelValues("/geodispatch.v1.LocationService/UpdateLocations", "Unavailable").Observe(2)
		h.WithLabelValues("/geodispatch.v1.QueryService/FindNearest", "OK").Observe(0.5)
		applied.Add(100)
	}
	dropped.WithLabelValues("stale").Add(3)
	dropped.WithLabelValues("duplicate").Add(4)
	report, err := finish()
	if err != nil {
		t.Fatal(err)
	}
	if report.Info["resolution"] != "8" || report.Info["faults"] != "none" {
		t.Errorf("server info %v", report.Info)
	}
	if u := report.Updates; u["applied"] != 100_000 || u["dropped"] != 7 || u["rejected"] != 0 {
		t.Errorf("update counts %v, want 100000 applied, 7 dropped, 0 rejected", u)
	}
	got := report.Times
	u := got["UpdateLocations"]
	if u.Count != 1000 {
		t.Errorf("%v calls counted, want 1000", u.Count)
	}
	for _, tt := range []struct {
		name string
		q    BucketQuantile
		want float64
	}{{"p50", u.P50, 5}, {"p99", u.P99, 9.9}, {"p99.9", u.P999, 9.99}} {
		if tt.q.High == nil || tt.q.Low > tt.want || *tt.q.High < tt.want || *tt.q.High > tt.q.Low*1.2 {
			t.Errorf("%s: limits %+v don't hold %v ms within 20%%", tt.name, tt.q, tt.want)
		} else if tt.q.Estimate < tt.q.Low || tt.q.Estimate > *tt.q.High {
			t.Errorf("%s: estimate %v is outside its own limits", tt.name, tt.q.Estimate)
		}
	}
	if q := got["FindNearest"]; q.Count != 1000 || q.P99.Low > 500 || *q.P99.High < 500 {
		t.Errorf("FindNearest: %+v", q)
	}
}

func TestServerHistogramEdges(t *testing.T) {
	h := histogram{bounds: []float64{0.001, 0.002, math.Inf(1)}, counts: []float64{0, 1, 10}}
	if q := h.quantile(0.99); q.High != nil || q.Low != 2 {
		t.Errorf("beyond the last bucket: %+v, want low 2 ms and no high", q)
	}
	if _, err := h.since(histogram{bounds: h.bounds, counts: []float64{0, 5, 20}}); err == nil {
		t.Error("counters that went backwards were accepted")
	}
	if q := (histogram{bounds: h.bounds, counts: []float64{0, 0, 0}}).quantile(0.99); q != (BucketQuantile{}) {
		t.Errorf("no calls: %+v", q)
	}
	if _, err := h.since(histogram{bounds: []float64{0.001, 0.003, math.Inf(1)}, counts: []float64{0, 0, 0}}); err == nil {
		t.Error("buckets with other bounds were accepted")
	}
	if _, err := WatchServer("http://127.0.0.1:1/metrics", time.Now())(); err == nil {
		t.Error("an unreachable server gave no error")
	}
}

// Within a bucket, calls are taken to be spread evenly: a rank a quarter of the way
// through the bucket's calls gets the value a quarter of the way through its range.
func TestServerQuantileInterpolates(t *testing.T) {
	h := histogram{bounds: []float64{0.001, 0.002, 0.004, math.Inf(1)}, counts: []float64{10, 30, 100, 100}}
	for _, tt := range []struct{ q, want, low, high float64 }{
		{0.05, 0.5, 0, 1},  // rank 5 of the first 10, from 0 to 1 ms
		{0.15, 1.25, 1, 2}, // rank 15: 5 of the 20 calls between 1 and 2 ms
		{0.65, 3, 2, 4},    // rank 65: 35 of the 70 calls between 2 and 4 ms
		{1, 4, 2, 4},       // the last call: the top of its bucket
	} {
		got := h.quantile(tt.q)
		if math.Abs(got.Estimate-tt.want) > 1e-9 || got.Low != tt.low || got.High == nil || *got.High != tt.high {
			t.Errorf("q %v: %+v, want estimate %v within %v to %v ms", tt.q, got, tt.want, tt.low, tt.high)
		}
	}
}

// A server without the info metric, or one that restarted, gives no report.
func TestWatchServerNeedsAStableServer(t *testing.T) {
	var body atomic.Value // the handler runs on the server's goroutines
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body.Load().(string))) }))
	defer srv.Close()
	const info = "# TYPE geodispatch_server_info gauge\ngeodispatch_server_info{resolution=\"%d\"} 1\n"
	body.Store("")
	finish := WatchServer(srv.URL, time.Now())
	time.Sleep(100 * time.Millisecond) // the first read happens now
	if _, err := finish(); err == nil {
		t.Error("a server without geodispatch_server_info was accepted")
	}
	body.Store(fmt.Sprintf(info, 9))
	finish = WatchServer(srv.URL, time.Now())
	time.Sleep(100 * time.Millisecond)
	body.Store(fmt.Sprintf(info, 10))
	if _, err := finish(); err == nil {
		t.Error("a server whose description changed during the run was accepted")
	}
	body.Store(fmt.Sprintf(info, 9))
	finish = WatchServer(srv.URL, time.Now())
	time.Sleep(100 * time.Millisecond)
	if _, err := finish(); err != nil {
		t.Errorf("a stable server: %v", err)
	}
}

func TestSaveMutexProfile(t *testing.T) {
	var asked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/debug/pprof/mutex" {
			http.NotFound(w, r) // like indexd without -mutex-profile-rate
			return
		}
		asked = r.URL.RawQuery
		_, _ = w.Write([]byte("profile"))
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "p.pb.gz")
	if err := SaveMutexProfile(srv.URL+"/metrics", time.Now(), 2500*time.Millisecond, path)(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "profile" || asked != "seconds=3" {
		t.Errorf("saved %q (%v), asked for %q; want the profile, for seconds=3", got, err, asked)
	}
	if err := SaveMutexProfile(srv.URL+"/other/metrics", time.Now(), time.Second, path)(); err == nil {
		t.Error("a server without the profile gave no error")
	}
}

func TestServerProblems(t *testing.T) {
	if p := (ServerReport{Updates: map[string]float64{"applied": 10, "dropped": 2}}).Problems(); len(p) != 0 {
		t.Errorf("no rejected updates: %q", p)
	}
	if p := (ServerReport{Updates: map[string]float64{"applied": 10, "rejected": 1}}).Problems(); len(p) != 1 {
		t.Errorf("one rejected update: %q, want one problem", p)
	}
}

// A server's other histograms are read for the window only, with their means, and its
// gauges at both ends; a change of term or of leadership makes the run unusable. NaN
// gauges are left out.
func TestWatchServerReadsOtherHistogramsAndGauges(t *testing.T) {
	reg := prometheus.NewRegistry()
	info := prometheus.NewGauge(prometheus.GaugeOpts{Name: serverInfo, Help: "x", ConstLabels: prometheus.Labels{"replica": "1"}})
	info.Set(1)
	commits := prometheus.NewHistogram(prometheus.HistogramOpts{Name: "geodispatch_commit_duration_seconds", Help: "x", Buckets: server.DurationBuckets()})
	snaps := prometheus.NewHistogram(prometheus.HistogramOpts{Name: "geodispatch_snapshot_duration_seconds", Help: "x", Buckets: server.DurationBuckets()})
	term := prometheus.NewGauge(prometheus.GaugeOpts{Name: "geodispatch_raft_term", Help: "x"})
	leads := prometheus.NewGauge(prometheus.GaugeOpts{Name: "geodispatch_raft_is_leader", Help: "x"})
	size := prometheus.NewGauge(prometheus.GaugeOpts{Name: "geodispatch_snapshot_bytes", Help: "x"})
	reg.MustRegister(info, commits, snaps, term, leads, size)
	scraped := make(chan struct{}, 2)
	metrics := promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		metrics.ServeHTTP(w, r)
		scraped <- struct{}{}
	}))
	defer srv.Close()

	term.Set(3)
	leads.Set(1)
	size.Set(100)
	for range 50 {
		commits.Observe(1) // before the window: must not count
	}
	from := time.Now()
	finish := WatchServer(srv.URL, from)
	<-scraped
	for range 100 {
		commits.Observe(0.004) // 4 ms
	}
	snaps.Observe(0.02)
	snaps.Observe(0.04)
	size.Set(250)
	finishing := time.Now()
	report, err := finish()
	finished := time.Now()
	if err != nil {
		t.Fatal(err)
	}
	<-scraped // the read at the end
	c := report.Histograms["geodispatch_commit_duration_seconds"]
	if c.Count != 100 || math.Abs(c.Mean-4) > 1e-6 || c.P50.Low > 4 || c.P50.High == nil || *c.P50.High < 4 {
		t.Errorf("commits in the window: %+v, want 100 of 4 ms", c)
	}
	if s := report.Histograms["geodispatch_snapshot_duration_seconds"]; s.Count != 2 || math.Abs(s.Mean-30) > 1e-6 {
		t.Errorf("snapshots in the window: %+v, want 2, 30 ms on average", s)
	}
	want := map[string]GaugeReading{"geodispatch_raft_term": {3, 3}, "geodispatch_raft_is_leader": {1, 1}, "geodispatch_snapshot_bytes": {100, 250}}
	for name, w := range want {
		if g := report.Gauges[name]; g != w {
			t.Errorf("%s: %+v, want %+v", name, g, w)
		}
	}
	if p := report.Problems(); len(p) != 0 || report.RaftChecks != "done" || report.GaugeGaps != nil {
		t.Errorf("a steady leader: problems %q, checks %q, gaps %q", p, report.RaftChecks, report.GaugeGaps)
	}
	// From is the time asked for; To, when finish read the server.
	if !report.From.Equal(from.UTC()) || report.To.Before(finishing) || report.To.After(finished) {
		t.Errorf("read from %v to %v, want from %v, and to within [%v, %v]", report.From, report.To, from.UTC(), finishing.UTC(), finished.UTC())
	}

	// Each change in the window alone: a new term, then a lost leadership.
	window := func(change func()) ServerReport {
		t.Helper()
		finish := WatchServer(srv.URL, time.Now())
		<-scraped
		change()
		report, err := finish()
		if err != nil {
			t.Fatal(err)
		}
		<-scraped // the read at the end
		return report
	}
	report = window(func() { term.Set(4) })
	if p := report.Problems(); len(p) != 1 || !strings.Contains(p[0], "Raft term went from 3 to 4") {
		t.Errorf("a new term alone: problems %q", p)
	}
	report = window(func() { leads.Set(0) })
	if p := report.Problems(); len(p) != 1 || !strings.Contains(p[0], "whether the server leads changed") {
		t.Errorf("a lost leadership alone: problems %q", p)
	}

	// A term that can't be read at the end: the check is incomplete, and says so.
	report = window(func() { term.Set(math.NaN()) })
	if _, ok := report.Gauges["geodispatch_raft_term"]; ok {
		t.Errorf("a NaN term was read: %+v", report.Gauges)
	}
	p := report.Problems()
	if report.RaftChecks != "incomplete" || !slices.Equal(report.GaugeGaps, []string{"geodispatch_raft_term: 4 at the start, NaN at the end"}) ||
		len(p) != 1 || !strings.Contains(p[0], "the election check is incomplete") {
		t.Errorf("a NaN term: checks %q, gaps %q, problems %q", report.RaftChecks, report.GaugeGaps, p)
	}
	if _, err := json.Marshal(report); err != nil {
		t.Errorf("the report can't be written: %v", err)
	}
}

// The election check is done only with both gauges read at both ends; one served at
// one end only leaves it incomplete.
func TestRaftChecks(t *testing.T) {
	both := map[string]float64{"geodispatch_raft_term": 2, "geodispatch_raft_is_leader": 1}
	read := map[string]GaugeReading{"geodispatch_raft_term": {2, 2}, "geodispatch_raft_is_leader": {1, 1}}
	for _, c := range []struct {
		name       string
		read       map[string]GaugeReading
		start, end map[string]float64
		want       string
	}{
		{"both read", read, both, both, "done"},
		{"none served", nil, nil, nil, "not served"},
		{"served at the start only", nil, both, nil, "incomplete"},
		{"one gauge only", map[string]GaugeReading{"geodispatch_raft_term": {2, 2}}, map[string]float64{"geodispatch_raft_term": 2}, map[string]float64{"geodispatch_raft_term": 2}, "incomplete"},
	} {
		if got := raftChecks(c.read, c.start, c.end); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A server with none of the other measures, indexd, reports none.
func TestWatchServerWithoutOtherMeasures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("# TYPE geodispatch_server_info gauge\ngeodispatch_server_info{resolution=\"9\"} 1\n"))
	}))
	defer srv.Close()
	finish := WatchServer(srv.URL, time.Now())
	report, err := finish()
	if err != nil || report.Histograms != nil || report.Gauges != nil || report.GaugeGaps != nil || report.RaftChecks != "not served" || len(report.Problems()) != 0 {
		t.Errorf("a server without them: %+v, %v", report, err)
	}
}
