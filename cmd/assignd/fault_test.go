//go:build linux && faultinject

package main

import (
	"context"
	"strings"
	"testing"
	"time"

	geov1 "github.com/suryatejb/geodispatch/api/geodispatch/v1"
)

// A replica whose log fails so that its state on disk is unknown (wal.ErrUnsafe: a
// sync fails, and so does cutting the failed write off) writes the boot-ID marker and
// exits with status 2; started again in the same boot, it refuses, before it opens the
// log.
func TestFaultInjectionUnsafeLogExitsThroughTheMarker(t *testing.T) {
	r := group(t, 1)[0]
	r.start(t, "-new", "-fault-fail-sync-after", "8")
	c := r.client(t)
	deadline := time.Now().Add(20 * time.Second)
	for i := 0; ; i++ {
		select {
		case <-r.exited:
		default:
			if time.Now().After(deadline) {
				t.Fatalf("the replica still runs after 20 s of updates; output:\n%s", r.out)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_, _ = c.UpdateVehicle(ctx, &geov1.UpdateVehicleRequest{VehicleId: "v", Seq: uint64(i + 1), Status: geov1.SelfStatus_SELF_STATUS_AVAILABLE})
			cancel()
			continue
		}
		break
	}
	if code := r.wait(t, time.Second); code != 2 || !strings.Contains(r.out.String(), "keeps it closed until the machine restarts") {
		t.Fatalf("exit %d, want 2 with the marker written; output:\n%s", code, r.out)
	}
	r.start(t)
	if code := r.wait(t, 10*time.Second); code != 1 || !strings.Contains(r.out.String(), "restart the machine") {
		t.Fatalf("the restart in the same boot: exit %d, want a refusal; output:\n%s", code, r.out)
	}
}
