//go:build faultinject

package index

import (
	"testing"
	"time"
)

// An update must wait while the read lock is held.
func TestUpdateWaitsForHeldReadLock(t *testing.T) {
	ix, err := New(9)
	if err != nil {
		t.Fatal(err)
	}
	held := make(chan struct{})
	go func() {
		ix.mu.RLock() // taken here, so the update below surely comes after it
		close(held)
		ix.mu.RUnlock()
	}()
	<-held
	go ix.HoldReadLock(100 * time.Millisecond)
	time.Sleep(10 * time.Millisecond) // let the hold begin
	start := time.Now()
	if err := ix.Apply(Update{VehicleID: "v", Seq: 1, Lat: 40.75, Lng: -73.96}); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited < 80*time.Millisecond {
		t.Errorf("the update took %v; it should have waited about 90 ms for the lock", waited)
	}
}
