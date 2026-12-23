package main

import (
	"testing"
	"time"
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
