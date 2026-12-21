// Package loadgen generates open-loop load for GeoDispatch: requests go out at times fixed
// in advance, whatever the server does, and latency is measured from those times.
//
// A closed-loop generator waits for a reply before sending the next request. When the
// server stalls, it stops sending, and the requests that would have waited are never
// measured ("coordinated omission"). Here, a request that could not be sent on time still
// counts its delay, because its latency starts at its scheduled time.
package loadgen

import (
	"fmt"
	"math/rand/v2"
	"time"
)

// Profile is a request rate over the run. Without RushHour the rate is Base throughout.
// With it, the rate climbs from Base to Peak over the first quarter of the run, stays at
// Peak for the middle half, and falls back to Base over the last quarter.
type Profile struct {
	Base     float64 // requests per second
	Peak     float64 // requests per second, used only with RushHour
	RushHour bool
	Length   time.Duration // the whole run, warm-up included
}

// Validate reports a profile that can't produce a schedule.
func (p Profile) Validate() error {
	switch {
	case p.Length <= 0:
		return fmt.Errorf("run length must be positive, got %v", p.Length)
	case p.Base < 0:
		return fmt.Errorf("rate must not be negative, got %v", p.Base)
	case p.RushHour && p.Peak < p.Base:
		return fmt.Errorf("rush-hour peak %v is below the base rate %v", p.Peak, p.Base)
	case p.RushHour && p.Base <= 0:
		return fmt.Errorf("rush hour needs a positive base rate")
	}
	return nil
}

// Rate returns the rate at time t into the run.
func (p Profile) Rate(t time.Duration) float64 {
	if !p.RushHour {
		return p.Base
	}
	x := float64(t) / float64(p.Length)
	switch {
	case x < 0.25:
		return p.Base + (p.Peak-p.Base)*x/0.25
	case x < 0.75:
		return p.Peak
	default:
		return p.Peak - (p.Peak-p.Base)*min(1, (x-0.75)/0.25)
	}
}

// Schedule returns the offsets from the start of the run at which requests are due,
// evenly spaced at the profile's rate. Even spacing, rather than random arrivals, keeps
// the generator's own noise out of the measured latency.
func Schedule(p Profile) []time.Duration {
	if p.Base <= 0 && !p.RushHour {
		return nil
	}
	var out []time.Duration
	for t := time.Duration(0); t < p.Length; {
		out = append(out, t)
		t += time.Duration(float64(time.Second) / p.Rate(t))
	}
	return out
}

// PoissonSchedule returns random request times whose average rate follows the profile:
// the gaps between requests are independent and exponentially distributed, as they are
// when many people act on their own. The same rng seed gives the same schedule.
//
// It draws requests at the profile's highest rate and keeps each with probability
// rate/highest, which gives the right distribution when the rate changes over the run too.
// At a steady rate every request is kept.
func PoissonSchedule(p Profile, rng *rand.Rand) []time.Duration {
	highest := p.Base
	if p.RushHour {
		highest = p.Peak
	}
	if highest <= 0 {
		return nil
	}
	var out []time.Duration
	for t := 0.0; ; {
		t += rng.ExpFloat64() / highest // seconds; summed as a float, so gaps aren't rounded
		due := time.Duration(t * float64(time.Second))
		if due >= p.Length {
			return out
		}
		if rng.Float64()*highest < p.Rate(due) {
			out = append(out, due)
		}
	}
}

// Clock is the time source, replaceable in tests.
type Clock interface {
	Now() time.Time
	Sleep(time.Duration)
}

// RealClock is the system clock.
type RealClock struct{}

// Now returns the current time.
func (RealClock) Now() time.Time { return time.Now() }

// Sleep pauses the calling goroutine.
func (RealClock) Sleep(d time.Duration) { time.Sleep(d) }

// Sent describes one request handed to the sender.
type Sent struct {
	Index     int
	Scheduled time.Time
	Sent      time.Time
}

// Dispatcher sends requests at their scheduled times.
type Dispatcher struct {
	Clock Clock
	// Slots bounds the requests in flight: a slot is taken before sending and given back
	// by the sender when the reply arrives. When none is free, the dispatcher waits (and
	// counts it). The waiting time still counts in the latency of every late request.
	Slots chan struct{}
	// Launch runs a send; in production it starts a goroutine.
	Launch func(func())
}

// Result counts what happened during Run.
type Result struct {
	Sent        int // requests handed to the sender
	Unsent      int // scheduled but not sent before the run ended
	SlotWaits   int // times no slot was free
	MaxLateness time.Duration
}

// Run sends each request at start+offset, or as soon after as it can, until all are sent
// or the stop time passes. send must release one slot when its request is done.
func (d Dispatcher) Run(start, stop time.Time, offsets []time.Duration, send func(Sent)) Result {
	var r Result
	for i, off := range offsets {
		due := start.Add(off)
		if now := d.Clock.Now(); due.After(now) {
			d.Clock.Sleep(due.Sub(now))
		}
		select {
		case d.Slots <- struct{}{}:
		default:
			r.SlotWaits++
			d.Slots <- struct{}{}
		}
		now := d.Clock.Now()
		if !now.Before(stop) {
			<-d.Slots
			r.Unsent = len(offsets) - i
			break
		}
		r.MaxLateness = max(r.MaxLateness, now.Sub(due))
		s := Sent{Index: i, Scheduled: due, Sent: now}
		d.Launch(func() { send(s) })
		r.Sent++
	}
	return r
}
