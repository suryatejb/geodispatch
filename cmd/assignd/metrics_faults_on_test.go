//go:build linux && faultinject

package main

import (
	"context"
	"testing"

	geov1 "github.com/suryatejb/geodispatch/api/geodispatch/v1"
)

// wantFaults is geodispatch_server_info's faults label in a fault-injection build whose
// replica fails no sync.
const wantFaults = "faultinject build; failing syncs off"

// A fault-injection build says so in geodispatch_server_info, with the syncs it is set to
// fail after, so that a result records that it ran against such a build.
func TestFaultInjectionServerInfoNamesTheFaults(t *testing.T) {
	r := group(t, 1)[0]
	addr := freeAddr(t)
	r.start(t, "-new", "-metrics", addr, "-fault-fail-sync-after", "100000")
	c := r.client(t)
	retry(t, func(ctx context.Context) (*geov1.UpdateVehicleResponse, error) { // the replica serves
		return c.UpdateVehicle(ctx, &geov1.UpdateVehicleRequest{VehicleId: "v", Seq: 1, Status: geov1.SelfStatus_SELF_STATUS_AVAILABLE})
	})
	info := scrape(t, addr)["geodispatch_server_info"].GetMetric()
	if len(info) != 1 {
		t.Fatalf("%d geodispatch_server_info series, want one", len(info))
	}
	faults := ""
	for _, l := range info[0].GetLabel() {
		if l.GetName() == "faults" {
			faults = l.GetValue()
		}
	}
	if want := "faultinject build; failing syncs after 100000 syncs"; faults != want {
		t.Fatalf("server info faults=%q, want %q", faults, want)
	}
}
