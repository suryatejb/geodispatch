//go:build faultinject

package server

import (
	"testing"
	"time"

	pb "github.com/suryatejb/geodispatch/api/geodispatch/v1"
)

// The server's call-time histogram must include time spent waiting for the index lock:
// the baseline relies on it to decide whether the lock has to change.
func TestCallTimeIncludesLockWait(t *testing.T) {
	f := start(t)
	done := make(chan struct{})
	go func() { f.index.HoldReadLock(100 * time.Millisecond); close(done) }()
	time.Sleep(10 * time.Millisecond) // let the hold begin
	if _, err := f.location.UpdateLocations(t.Context(), &pb.UpdateLocationsRequest{Updates: []*pb.LocationUpdate{valid()}}); err != nil {
		t.Fatal(err)
	}
	<-done
	families, err := f.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, fam := range families {
		if fam.GetName() != "geodispatch_rpc_duration_seconds" {
			continue
		}
		for _, m := range fam.GetMetric() {
			h := m.GetHistogram()
			if h.GetSampleCount() == 1 && h.GetSampleSum() >= 0.080 {
				return
			}
			t.Errorf("recorded %d calls taking %.1f ms in all; want 1 call of about 90 ms", h.GetSampleCount(), 1000*h.GetSampleSum())
		}
		return
	}
	t.Error("no call-time histogram")
}
