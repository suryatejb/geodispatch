package main

import (
	"math"
	"testing"
	"time"
)

// check refuses every setting that can't give a meaningful run, and accepts the defaults.
func TestCheckRefusesBadSettings(t *testing.T) {
	good := Config{
		Vehicles: 10_000, UpdateRate: 10_000, BatchSize: 100, QueryRate: 2_000,
		MaxInFlight: 256, Arrivals: "even", RushPeakFactor: 2,
	}
	if err := check(good, 10, time.Minute, 10*time.Second, "", false); err != nil {
		t.Fatalf("the defaults were refused: %v", err)
	}
	rush := good
	rush.RushHour = true
	if err := check(rush, 10, time.Minute, 10*time.Second, "", false); err != nil {
		t.Errorf("rush hour with peak 2 was refused: %v", err)
	}
	noQueries := rush
	noQueries.QueryRate = 0 // the "without queries" side of the lock rule
	if err := check(noQueries, 10, time.Minute, 10*time.Second, "", false); err != nil {
		t.Errorf("rush hour without queries was refused: %v", err)
	}
	with := func(f func(*Config)) Config { c := good; f(&c); return c }
	for name, tt := range map[string]struct {
		c       Config
		k       uint
		d, w    time.Duration
		metrics string
		mutex   bool
	}{
		"no duration":               {good, 10, 0, 0, "", false},
		"warm-up as long as run":    {good, 10, time.Minute, time.Minute, "", false},
		"k 0":                       {good, 0, time.Minute, 0, "", false},
		"k 101":                     {good, 101, time.Minute, 0, "", false},
		"batch 0":                   {with(func(c *Config) { c.BatchSize = 0 }), 10, time.Minute, 0, "", false},
		"batch over the limit":      {with(func(c *Config) { c.BatchSize = 1001 }), 10, time.Minute, 0, "", false},
		"fewer vehicles than batch": {with(func(c *Config) { c.Vehicles = 99 }), 10, time.Minute, 0, "", false},
		"no in-flight slots":        {with(func(c *Config) { c.MaxInFlight = 0 }), 10, time.Minute, 0, "", false},
		"profile without metrics":   {good, 10, time.Minute, 0, "", true},
		"unknown arrivals":          {with(func(c *Config) { c.Arrivals = "bursty" }), 10, time.Minute, 0, "", false},
		"rush peak below 1":         {with(func(c *Config) { c.RushHour = true; c.RushPeakFactor = 0.5 }), 10, time.Minute, 0, "", false},
		"rush peak NaN":             {with(func(c *Config) { c.RushHour = true; c.RushPeakFactor = math.NaN() }), 10, time.Minute, 0, "", false},
		"negative update rate":      {with(func(c *Config) { c.UpdateRate = -1 }), 10, time.Minute, 0, "", false},
		"infinite query rate":       {with(func(c *Config) { c.QueryRate = math.Inf(1) }), 10, time.Minute, 0, "", false},
	} {
		if err := check(tt.c, tt.k, tt.d, tt.w, tt.metrics, tt.mutex); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
