// Package loadgen generates open-loop load for GeoDispatch: requests go out at times fixed
// in advance, whatever the server does, and latency is measured from those times.
//
// A closed-loop generator waits for a reply before sending the next request. When the
// server stalls, it stops sending, and the requests that would have waited are never
// measured ("coordinated omission"). Here, a request that could not be sent on time still
// counts its delay, because its latency starts at its scheduled time.
package loadgen

import (
	"errors"
	"fmt"
	"math"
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

// Validate reports a profile that can't produce a schedule, or would produce one other
// than it describes.
func (p Profile) Validate() error {
	switch {
	case p.Length <= 0:
		return fmt.Errorf("run length must be positive, got %v", p.Length)
	case math.IsNaN(p.Base) || math.IsInf(p.Base, 0) || p.Base < 0:
		return fmt.Errorf("rate must be a number of zero or more, got %v", p.Base)
	case !p.RushHour:
		return nil
	case math.IsNaN(p.Peak) || math.IsInf(p.Peak, 0) || p.Peak < p.Base:
		// A peak below the base would turn the ramps upside down, and the Poisson
		// schedule, which draws at the peak rate, would no longer follow the profile.
		return fmt.Errorf("rush-hour peak %v must be a number at or above the base rate %v", p.Peak, p.Base)
	case p.Base == 0 && p.Peak > 0:
		// The rate would start at zero, and the first gap would never end.
		return errors.New("rush hour needs a positive base rate")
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
//
// phase, from 0 up to 1, delays the first request by that share of the first gap. Two
// streams started at the same moment, with rates in a whole-number ratio, would otherwise
// line up exactly (every 20th query due at the same moment as an update batch, at 2,000
// and 100 per second), so that how often they meet would be fixed rather than sampled.
func Schedule(p Profile, phase float64) ([]time.Duration, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if math.IsNaN(phase) || phase < 0 || phase >= 1 {
		return nil, fmt.Errorf("phase must be at least 0 and below 1, got %v", phase)
	}
	if p.Base == 0 {
		return nil, nil // Validate allows a zero base only with a zero peak
	}
	var out []time.Duration
	for t := time.Duration(phase * float64(time.Second) / p.Rate(0)); t < p.Length; {
		out = append(out, t)
		t += time.Duration(float64(time.Second) / p.Rate(t))
	}
	return out, nil
}

// PoissonSchedule returns random request times whose average rate follows the profile:
// the gaps between requests are independent and exponentially distributed, as they are
// when many people act on their own. The same rng seed gives the same schedule.
//
// It draws requests at the profile's highest rate and keeps each with probability
// rate/highest, which gives the right distribution when the rate changes over the run too.
// At a steady rate every request is kept.
func PoissonSchedule(p Profile, rng *rand.Rand) ([]time.Duration, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	highest := p.Base
	if p.RushHour {
		highest = p.Peak
	}
	if highest == 0 {
		return nil, nil
	}
	var out []time.Duration
	for t := 0.0; ; {
		t += rng.ExpFloat64() / highest // seconds; summed as a float, so gaps aren't rounded
		due := time.Duration(t * float64(time.Second))
		if due >= p.Length {
			return out, nil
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
	After(time.Duration) <-chan time.Time
}

// RealClock is the system clock.
type RealClock struct{}

// Now returns the current time.
func (RealClock) Now() time.Time { return time.Now() }

// Sleep pauses the calling goroutine.
func (RealClock) Sleep(d time.Duration) { time.Sleep(d) }

// After is time.After.
func (RealClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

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
	// MeasureFrom is the end of the warm-up. Waits for a slot and lateness are counted
	// for the measured window apart from the warm-up, by each request's scheduled time:
	// connecting to the server makes the first requests slow, and that must not count
	// against the setting being measured.
	MeasureFrom time.Time
}

// Result counts what happened during Run.
type Result struct {
	Sent   int // requests handed to the sender
	Unsent int // scheduled but not sent before the stop time: always the last ones
	// SlotWaits counts the measured requests that found no slot free, and MaxLateness is
	// the most a measured request went out after its time.
	SlotWaits   int
	MaxLateness time.Duration
	// WarmupSlotWaits is SlotWaits for the warm-up.
	WarmupSlotWaits int
	// SentPerSecond counts the requests sent in each second of the run (index 0 is the
	// first second after start), by the time they went out.
	SentPerSecond []int
}

// Run sends each request at start+offset, or as soon after as it can, until all are sent
// or the stop time passes. send must release one slot when its request is done.
func (d Dispatcher) Run(start, stop time.Time, offsets []time.Duration, send func(Sent)) Result {
	r := Result{SentPerSecond: make([]int, seconds(stop.Sub(start)))}
	for i, off := range offsets {
		due := start.Add(off)
		measured := !due.Before(d.MeasureFrom)
		if now := d.Clock.Now(); due.After(now) {
			d.Clock.Sleep(due.Sub(now))
		}
		select {
		case d.Slots <- struct{}{}:
		default:
			if measured {
				r.SlotWaits++
			} else {
				r.WarmupSlotWaits++
			}
			// Wait for a slot, but not past the stop time: a server that never answers
			// must not keep the run going.
			select {
			case d.Slots <- struct{}{}:
			case <-d.Clock.After(stop.Sub(d.Clock.Now())):
				r.Unsent = len(offsets) - i
				return r
			}
		}
		now := d.Clock.Now()
		if !now.Before(stop) {
			<-d.Slots
			r.Unsent = len(offsets) - i
			break
		}
		if measured {
			r.MaxLateness = max(r.MaxLateness, now.Sub(due))
		}
		r.SentPerSecond[int(now.Sub(start)/time.Second)]++
		s := Sent{Index: i, Scheduled: due, Sent: now}
		d.Launch(func() { send(s) })
		r.Sent++
	}
	return r
}

// seconds is the number of whole or part seconds in d.
func seconds(d time.Duration) int { return int((d + time.Second - 1) / time.Second) }

// PerSecond counts the offsets in each second from the start.
func PerSecond(offsets []time.Duration, length time.Duration) []int {
	out := make([]int, seconds(length))
	for _, off := range offsets {
		out[int(off/time.Second)]++
	}
	return out
}
