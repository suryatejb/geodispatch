package main

import (
	"strings"
	"testing"
	"time"

	"github.com/suryatejb/geodispatch/internal/loadgen"
)

// check refuses settings that can't give a meaningful run, and takes the defaults.
func TestCheckRefusesBadSettings(t *testing.T) {
	good := Config{Vehicles: 2000, Rate: 500, MaxInFlight: 256, Arrivals: "even"}
	if err := check(good, time.Minute, 10*time.Second); err != nil {
		t.Fatalf("the defaults: %v", err)
	}
	for _, tt := range []struct {
		name             string
		c                Config
		duration, warmup time.Duration
	}{
		{"no duration", good, 0, 0},
		{"warm-up as long as the run", good, time.Minute, time.Minute},
		{"negative warm-up", good, time.Minute, -time.Second},
		{"no vehicles", Config{Rate: 500, MaxInFlight: 1, Arrivals: "even"}, time.Minute, 0},
		{"no requests in flight", Config{Vehicles: 1, Rate: 500, Arrivals: "even"}, time.Minute, 0},
		{"unknown arrivals", Config{Vehicles: 1, Rate: 500, MaxInFlight: 1, Arrivals: "bursty"}, time.Minute, 0},
		{"no rate", Config{Vehicles: 1, MaxInFlight: 1, Arrivals: "even"}, time.Minute, 0},
	} {
		if err := check(tt.c, tt.duration, tt.warmup); err == nil {
			t.Errorf("%s: accepted", tt.name)
		}
	}
}

// A run is invalid for each reason alone, and valid with none; without -metrics the
// server is not asked.
func TestInvalidBecause(t *testing.T) {
	steady := &loadgen.ServerReport{RaftChecks: "done", Gauges: map[string]loadgen.GaugeReading{"geodispatch_raft_term": {Start: 2, End: 2}}}
	election := &loadgen.ServerReport{RaftChecks: "done", Gauges: map[string]loadgen.GaugeReading{"geodispatch_raft_term": {Start: 2, End: 3}}}
	rides := loadgen.RideReport{Vehicles: 2, FreeAtEnd: 2}
	if got := invalidBecause(steady, nil, true, rides); got == nil || len(got) != 0 {
		t.Fatalf("a good run: %q, want an empty list", got)
	}
	if got := invalidBecause(nil, nil, true, rides); len(got) != 0 {
		t.Fatalf("a good run without -metrics: %q", got)
	}
	for _, c := range []struct {
		name           string
		server         *loadgen.ServerReport
		assign         []string
		completesEnded bool
		rides          loadgen.RideReport
		want           string
	}{
		{"an election", election, nil, true, rides, "there was an election"},
		{"the assigns'", steady, []string{"Assign: 2 calls failed"}, true, rides, "Assign: 2 calls failed"},
		{"completes still running", steady, nil, false, rides, "completes still running"},
		{"a vehicle not back", steady, nil, true, loadgen.RideReport{Vehicles: 2, FreeAtEnd: 1}, "1 of 2 vehicles free at the end"},
	} {
		got := invalidBecause(c.server, c.assign, c.completesEnded, c.rides)
		if len(got) != 1 || !strings.Contains(got[0], c.want) {
			t.Errorf("%s: %q, want only %q", c.name, got, c.want)
		}
	}
}
