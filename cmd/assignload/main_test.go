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

// A run is invalid for each reason alone, and valid with none. A run counts only if the
// election check ran and found no election, and the server reported its Assign times:
// with an election or a change of leadership in the window, without -metrics, against a
// server without the Raft gauges, with the check incomplete or in any state but done, or
// with no Assign answered OK counted by the server in the window, it is invalid.
func TestInvalidBecause(t *testing.T) {
	times := map[string]loadgen.ServerSide{"Assign": {Count: 40}}
	steady := &loadgen.ServerReport{RaftChecks: "done", Times: times, Gauges: map[string]loadgen.GaugeReading{"geodispatch_raft_term": {Start: 2, End: 2}}}
	election := &loadgen.ServerReport{RaftChecks: "done", Times: times, Gauges: map[string]loadgen.GaugeReading{"geodispatch_raft_term": {Start: 2, End: 3}}}
	notServed := &loadgen.ServerReport{RaftChecks: "not served", Times: times}
	leaderChanged := &loadgen.ServerReport{RaftChecks: "done", Times: times, Gauges: map[string]loadgen.GaugeReading{
		"geodispatch_raft_term": {Start: 2, End: 2}, "geodispatch_raft_is_leader": {Start: 1, End: 0}}}
	incomplete := &loadgen.ServerReport{RaftChecks: "incomplete", Times: times, GaugeGaps: []string{"geodispatch_raft_term: 2 at the start, NaN at the end"}}
	unknown := &loadgen.ServerReport{RaftChecks: "", Times: times}
	noTimes := &loadgen.ServerReport{RaftChecks: "done", Times: map[string]loadgen.ServerSide{"UpdateVehicle": {Count: 40}}}
	noneInWindow := &loadgen.ServerReport{RaftChecks: "done", Times: map[string]loadgen.ServerSide{"Assign": {}}}
	rides := loadgen.RideReport{Vehicles: 2, FreeAtEnd: 2}
	if got := invalidBecause(steady, nil, true, rides); got == nil || len(got) != 0 {
		t.Fatalf("a good run: %q, want an empty list", got)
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
		{"no -metrics", nil, nil, true, rides, "no -metrics: the election check did not run"},
		{"the leadership changed", leaderChanged, nil, true, rides, "whether the server leads changed during the run"},
		{"the check incomplete", incomplete, nil, true, rides, "the election check is incomplete"},
		{"the check in no known state", unknown, nil, true, rides, `the election check's state is "", not done`},
		{"no Raft gauges", notServed, nil, true, rides, "serves neither geodispatch_raft_term nor geodispatch_raft_is_leader: the election check did not run"},
		{"no Assign times", noTimes, nil, true, rides, "the server reported no Assign times"},
		{"no Assign in the window", noneInWindow, nil, true, rides, "the server reported no Assign times"},
	} {
		got := invalidBecause(c.server, c.assign, c.completesEnded, c.rides)
		if len(got) != 1 || !strings.Contains(got[0], c.want) {
			t.Errorf("%s: %q, want only %q", c.name, got, c.want)
		}
	}
}

// The completes counted are those from the end of the warm-up to the end of the run, and
// their rate is over that window alone.
func TestCompletesInWindow(t *testing.T) {
	start := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	var from, to time.Time
	n, rate := completesInWindow(func(f, e time.Time) int64 { from, to = f, e; return 450 }, start, 10*time.Second, 100*time.Second)
	if !from.Equal(start.Add(10*time.Second)) || !to.Equal(start.Add(100*time.Second)) {
		t.Errorf("counted from %v to %v, want from %v to %v", from, to, start.Add(10*time.Second), start.Add(100*time.Second))
	}
	if n != 450 || rate != 5 {
		t.Errorf("%d completes at %v a second, want 450 at 5 (over the 90 s window)", n, rate)
	}
}
