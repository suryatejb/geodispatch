package loadgen

import (
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// The server's times are read twice, and only calls in between count: not the warm-up,
// not failed calls, and not another method's.
func TestWatchServerMeasuresOnlyTheWindow(t *testing.T) {
	reg := prometheus.NewRegistry()
	h := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: serverHistogram, Buckets: prometheus.ExponentialBuckets(50e-6, math.Pow(2, 0.25), 64),
	}, []string{"method", "code"})
	reg.MustRegister(h)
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
	}
	finish := WatchServer(srv.URL, time.Now())
	<-scraped
	for i := range 1000 {
		updates.Observe(float64(i+1) / 1000 * 0.010) // 0.01 to 10 ms
		h.WithLabelValues("/geodispatch.v1.LocationService/UpdateLocations", "Unavailable").Observe(2)
		h.WithLabelValues("/geodispatch.v1.QueryService/FindNearest", "OK").Observe(0.5)
	}
	got, err := finish()
	if err != nil {
		t.Fatal(err)
	}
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
	if _, err := WatchServer("http://127.0.0.1:1/metrics", time.Now())(); err == nil {
		t.Error("an unreachable server gave no error")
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
