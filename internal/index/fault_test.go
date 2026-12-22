//go:build faultinject

package index

import (
	"testing"
	"time"
)

// An update must wait while the read lock is held. The hold reports when it has the lock,
// so the test doesn't depend on how fast goroutines start. The hold lasts at least hold
// from that moment, so an update issued before then can't finish before then.
func TestUpdateWaitsForHeldReadLock(t *testing.T) {
	ix, err := New(9)
	if err != nil {
		t.Fatal(err)
	}
	const hold = 200 * time.Millisecond
	acquired := make(chan time.Time, 1)
	go ix.HoldReadLock(hold, func() { acquired <- time.Now() })
	got := <-acquired
	issued := time.Now()
	if issued.Sub(got) > hold/2 {
		t.Skipf("the update was issued %v after the hold began; too late to test the wait", issued.Sub(got))
	}
	if err := ix.Apply(Update{VehicleID: "v", Seq: 1, Lat: 40.75, Lng: -73.96}); err != nil {
		t.Fatal(err)
	}
	if done, released := time.Now(), got.Add(hold); done.Before(released) {
		t.Errorf("the update finished %v before the read lock was released; it did not wait", released.Sub(done))
	}
}
