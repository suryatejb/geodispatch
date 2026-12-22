//go:build faultinject

package server

import (
	"testing"
	"time"

	pb "github.com/suryatejb/geodispatch/api/geodispatch/v1"
)

// The server's call-time histogram must include time spent waiting for the index lock:
// the baseline relies on it to decide whether the lock has to change. The hold reports
// when it has the lock; the call is issued at once, so it must wait at least until the
// hold ends, and the server's own time for it must show most of that wait.
func TestCallTimeIncludesLockWait(t *testing.T) {
	f := start(t)
	const hold = 200 * time.Millisecond
	acquired := make(chan time.Time, 1)
	go f.index.HoldReadLock(hold, func() { acquired <- time.Now() })
	got := <-acquired
	issued := time.Now()
	if issued.Sub(got) > hold/2 {
		t.Skipf("the call was issued %v after the hold began; too late to test the wait", issued.Sub(got))
	}
	if _, err := f.location.UpdateLocations(t.Context(), &pb.UpdateLocationsRequest{Updates: []*pb.LocationUpdate{valid()}}); err != nil {
		t.Fatal(err)
	}
	// At least half of the wait left when the call was issued. The rest allows for the
	// time between issuing the call and the server starting its clock.
	want := got.Add(hold).Sub(issued) / 2
	f.timedCalls(t, pb.LocationService_UpdateLocations_FullMethodName, "OK", 1) // timed just after the reply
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
			if h.GetSampleCount() == 1 && h.GetSampleSum() >= want.Seconds() {
				return
			}
			t.Errorf("recorded %d calls taking %.1f ms in all; want 1 call of at least %v", h.GetSampleCount(), 1000*h.GetSampleSum(), want)
		}
		return
	}
	t.Error("no call-time histogram")
}
