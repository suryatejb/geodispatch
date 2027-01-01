//go:build linux && faultinject

package main

import (
	"context"
	"strings"
	"syscall"
	"testing"
	"time"

	geov1 "github.com/suryatejb/geodispatch/api/geodispatch/v1"
	"github.com/suryatejb/geodispatch/internal/raftnode/bootmark"
)

// A replica whose log fails so that its state on disk is unknown (wal.ErrUnsafe: a
// sync fails, and so does cutting the failed write off) writes the boot-ID marker and
// exits with status 3 (bootmark.ExitStatus); started again in the same boot, it refuses, before it opens the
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
	if code := r.wait(t, time.Second); code != bootmark.ExitStatus || !strings.Contains(r.out.String(), "keeps it closed until the machine restarts") {
		t.Fatalf("exit %d, want bootmark.ExitStatus with the marker written; output:\n%s", code, r.out)
	}
	// The running replica failed, not its start; and the marker was written before the
	// servers and the log were stopped.
	if out := r.out.String(); !strings.Contains(out, "the replica stopped:") || strings.Contains(out, "assignd: stopping") {
		t.Fatalf("want the running replica's failure, with the marker written before stopping; output:\n%s", out)
	}
	r.start(t)
	if code := r.wait(t, 10*time.Second); code != 1 || !strings.Contains(r.out.String(), "restart the machine") {
		t.Fatalf("the restart in the same boot: exit %d, want a refusal; output:\n%s", code, r.out)
	}
}

// The same, when the log fails as it is opened: a replica restarted with every sync
// failing gets wal.ErrUnsafe from the sync of what it read, exits through the marker,
// and is refused in the same boot.
func TestFaultInjectionUnsafeOpenExitsThroughTheMarker(t *testing.T) {
	r := group(t, 1)[0]
	r.start(t, "-new")
	c := r.client(t)
	retry(t, func(ctx context.Context) (*geov1.UpdateVehicleResponse, error) {
		return c.UpdateVehicle(ctx, &geov1.UpdateVehicleRequest{VehicleId: "v", Seq: 1, Status: geov1.SelfStatus_SELF_STATUS_AVAILABLE})
	})
	if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		r.failedKill(t, err)
	}
	if code := r.wait(t, 15*time.Second); code != 0 {
		t.Fatalf("exit %d after SIGTERM; output:\n%s", code, r.out)
	}
	r.start(t, "-fault-fail-sync-after", "0")
	if code := r.wait(t, 10*time.Second); code != bootmark.ExitStatus || !strings.Contains(r.out.String(), "keeps it closed until the machine restarts") {
		t.Fatalf("exit %d, want bootmark.ExitStatus with the marker written; output:\n%s", code, r.out)
	}
	if strings.Contains(r.out.String(), "assignd: id=") {
		t.Fatalf("the replica started, so its log failed after Start, not in it; output:\n%s", r.out)
	}
	r.start(t)
	if code := r.wait(t, 10*time.Second); code != 1 || !strings.Contains(r.out.String(), "restart the machine") {
		t.Fatalf("the restart in the same boot: exit %d, want a refusal; output:\n%s", code, r.out)
	}
}
