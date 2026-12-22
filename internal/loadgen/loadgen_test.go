package loadgen

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// fakeClock advances only when slept on, or when a test moves it.
type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time        { return c.now }
func (c *fakeClock) Sleep(d time.Duration) { c.now = c.now.Add(d) }

// After never fires: the tests that use the fake clock never wait for a slot.
func (c *fakeClock) After(time.Duration) <-chan time.Time { return nil }

// even and poisson are Schedule and PoissonSchedule for profiles that must be valid.
func even(t *testing.T, p Profile, phase float64) []time.Duration {
	t.Helper()
	out, err := Schedule(p, phase)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func poisson(t *testing.T, p Profile, rng *rand.Rand) []time.Duration {
	t.Helper()
	out, err := PoissonSchedule(p, rng)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestScheduleMatchesTheRate(t *testing.T) {
	steady := even(t, Profile{Base: 200, Length: 10 * time.Second}, 0)
	if len(steady) != 2000 {
		t.Errorf("200/s for 10 s scheduled %d requests, want 2000", len(steady))
	}
	for i := 1; i < len(steady); i++ {
		if steady[i]-steady[i-1] != 5*time.Millisecond {
			t.Fatalf("gap %d is %v, want 5ms", i, steady[i]-steady[i-1])
		}
	}
	// Rush hour: base 100, peak 300 over 20 s. The average rate is 100 + 200*(0.25/2 +
	// 0.5 + 0.25/2) = 250, so about 5,000 requests, with the peak in the middle half.
	rush := even(t, Profile{Base: 100, Peak: 300, RushHour: true, Length: 20 * time.Second}, 0)
	if n := len(rush); math.Abs(float64(n)-5000) > 25 {
		t.Errorf("rush hour scheduled %d requests, want about 5000", n)
	}
	inMiddle := 0
	for _, off := range rush {
		if off >= 5*time.Second && off < 15*time.Second {
			inMiddle++
		}
	}
	if math.Abs(float64(inMiddle)-3000) > 5 {
		t.Errorf("%d requests in the peak half, want about 3000", inMiddle)
	}
	if len(even(t, Profile{Base: 0, Length: time.Second}, 0)) != 0 {
		t.Error("rate 0 scheduled requests")
	}
	// The "without queries" side of the lock rule, in a rush-hour run: no requests, and
	// no endless first gap.
	if len(even(t, Profile{Base: 0, Peak: 0, RushHour: true, Length: time.Second}, 0.5)) != 0 {
		t.Error("rate 0 at rush hour scheduled requests")
	}
}

// The phase moves the whole schedule by a share of the first gap, and nothing else.
func TestScheduleStartsAtThePhase(t *testing.T) {
	p := Profile{Base: 100, Length: time.Second}
	plain, shifted := even(t, p, 0), even(t, p, 0.25)
	if shifted[0] != 2500*time.Microsecond {
		t.Errorf("first request at %v, want 2.5ms (a quarter of the 10 ms gap)", shifted[0])
	}
	if len(shifted) != len(plain) {
		t.Fatalf("%d requests with the phase, %d without", len(shifted), len(plain))
	}
	for i := range plain {
		if shifted[i]-plain[i] != 2500*time.Microsecond {
			t.Fatalf("request %d moved by %v, want 2.5ms", i, shifted[i]-plain[i])
		}
	}
	for _, bad := range []float64{-0.1, 1, math.NaN()} {
		if _, err := Schedule(p, bad); err == nil {
			t.Errorf("phase %v was accepted", bad)
		}
	}
}

func TestProfileValidate(t *testing.T) {
	for _, bad := range []Profile{
		{Base: 1, Length: 0},
		{Base: -1, Length: time.Second},
		{Base: math.NaN(), Length: time.Second},
		{Base: math.Inf(1), Length: time.Second},
		{Base: 10, Peak: 5, RushHour: true, Length: time.Second}, // a peak factor below 1
		{Base: 10, Peak: math.NaN(), RushHour: true, Length: time.Second},
		{Base: 0, Peak: 5, RushHour: true, Length: time.Second},
	} {
		if bad.Validate() == nil {
			t.Errorf("%+v was accepted", bad)
		}
		// The schedules refuse it too, instead of hanging or drawing the wrong process.
		if _, err := Schedule(bad, 0); err == nil {
			t.Errorf("Schedule accepted %+v", bad)
		}
		if _, err := PoissonSchedule(bad, rand.New(rand.NewPCG(1, 1))); err == nil {
			t.Errorf("PoissonSchedule accepted %+v", bad)
		}
	}
	for _, good := range []Profile{
		{Base: 10, Peak: 20, RushHour: true, Length: time.Second},
		{Base: 10, Peak: 10, RushHour: true, Length: time.Second},
		{Base: 0, Peak: 0, RushHour: true, Length: time.Second},
		{Base: 0, Length: time.Second},
	} {
		if err := good.Validate(); err != nil {
			t.Errorf("%+v: %v", good, err)
		}
	}
}

// The open-loop property, with a fake clock: when the server is slow and the in-flight
// bound is reached, requests go out late, and latency from the scheduled time shows the
// wait while latency from the send time hides it.
func TestDispatcherKeepsTheScheduleAndCountsDelay(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1000, 0)}
	start := clock.now
	slots := make(chan struct{}, 1)
	rec := NewRecorder(start, time.Hour)
	const service = 50 * time.Millisecond // each request takes this long, one at a time
	d := Dispatcher{Clock: clock, Slots: slots, Launch: func(f func()) { f() }}
	offsets := even(t, Profile{Base: 100, Length: time.Second}, 0) // every 10 ms
	res := d.Run(start, start.Add(time.Hour), offsets, func(s Sent) {
		clock.Sleep(service)
		rec.Record(s, clock.Now(), "")
		<-slots
	})
	if res.Sent != 100 || res.Unsent != 0 {
		t.Fatalf("sent %d, unsent %d; want 100, 0", res.Sent, res.Unsent)
	}
	fromSent, fromScheduled := Summarize(rec.FromSent), Summarize(rec.FromScheduled)
	// Histograms keep 3 significant digits, so values read back within 0.1%.
	if math.Abs(fromSent.Max-50) > 50*0.001 {
		t.Errorf("latency from send: max %v ms, want 50", fromSent.Max)
	}
	// Request i is sent at 50i ms but was due at 10i ms: the last waits 99*40 = 3960 ms
	// before it is sent, then 50 ms for the reply.
	if want := 4010.0; math.Abs(fromScheduled.Max-want) > want*0.001 {
		t.Errorf("latency from schedule: max %v ms, want %v", fromScheduled.Max, want)
	}
}

func TestDispatcherStopsAtTheEnd(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1000, 0)}
	start := clock.now
	slots := make(chan struct{}, 2)
	d := Dispatcher{Clock: clock, Slots: slots, Launch: func(f func()) { f() }}
	offsets := even(t, Profile{Base: 100, Length: time.Second}, 0)
	var held int
	res := d.Run(start, start.Add(500*time.Millisecond), offsets, func(Sent) {
		held++
		if held%2 == 0 { // every second send frees both slots, after a while
			clock.Sleep(30 * time.Millisecond)
			<-slots
			<-slots
		}
	})
	if res.Sent+res.Unsent != len(offsets) || res.Unsent == 0 {
		t.Errorf("sent %d + unsent %d, want all %d accounted for and some unsent", res.Sent, res.Unsent, len(offsets))
	}
	if res.MaxLateness <= 0 {
		t.Error("no lateness recorded although sends were slowed down")
	}
}

func TestHotSpotsFollowZipf(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 7))
	h, err := NewHotSpots(GeoPulseBox, HotSpotConfig{Count: 5, Exponent: 1, Fraction: 1, SpreadM: 100}, rng)
	if err != nil {
		t.Fatal(err)
	}
	const draws = 200_000
	counts := make([]int, 5)
	for range draws {
		counts[h.SpotIndex(rng)]++
	}
	total := 1 + 1.0/2 + 1.0/3 + 1.0/4 + 1.0/5
	for rank, n := range counts {
		want := draws / float64(rank+1) / total
		if math.Abs(float64(n)-want) > 4*math.Sqrt(want) {
			t.Errorf("spot %d drawn %d times, want about %.0f", rank+1, n, want)
		}
	}
}

func TestHotSpotsAreReproducibleAndInTheBox(t *testing.T) {
	draw := func() [][2]float64 {
		rng := rand.New(rand.NewPCG(42, 1))
		h, err := NewHotSpots(GeoPulseBox, HotSpotConfig{Count: 12, Exponent: 1.2, Fraction: 0.6, SpreadM: 2000}, rng)
		if err != nil {
			t.Fatal(err)
		}
		var out [][2]float64
		for range 5000 {
			lat, lng := h.Point(rng)
			if !GeoPulseBox.Contains(lat, lng) {
				t.Fatalf("point %v, %v is outside the box", lat, lng)
			}
			out = append(out, [2]float64{lat, lng})
		}
		return out
	}
	a, b := draw(), draw()
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("the same seed gave different point %d", i)
		}
	}
	if _, err := NewHotSpots(GeoPulseBox, HotSpotConfig{Count: 0, Exponent: 1, Fraction: 0.5, SpreadM: 1}, rng0()); err == nil {
		t.Error("hot spots with no spots were accepted")
	}
}

func rng0() *rand.Rand { return rand.New(rand.NewPCG(0, 0)) }

// Vehicles stay in the box at bounded speed, and every update has a higher seq.
func TestFleetMovesWithinTheBox(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 3))
	spots, err := NewHotSpots(GeoPulseBox, HotSpotConfig{Count: 3, Exponent: 1, Fraction: 0.5, SpreadM: 500}, rng)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(0, 0)
	const maxKmh = 120
	f := NewFleet(50, GeoPulseBox, spots, maxKmh, rng, now)
	last := map[string]Vehicle{}
	for step := range 2000 {
		now = now.Add(2 * time.Second) // 2,000 steps of 2 s: long enough to reach every edge
		for _, v := range f.NextUpdates(25, now) {
			if !GeoPulseBox.Contains(v.Lat, v.Lng) {
				t.Fatalf("step %d: %s left the box: %v, %v", step, v.ID, v.Lat, v.Lng)
			}
			if v.SpeedKmh < 0 || v.SpeedKmh > maxKmh {
				t.Fatalf("speed %v out of range", v.SpeedKmh)
			}
			if p, ok := last[v.ID]; ok {
				if v.Seq != p.Seq+1 {
					t.Fatalf("%s: seq %d after %d", v.ID, v.Seq, p.Seq)
				}
				// Distance moved is at most top speed times time, plus a little for
				// bouncing off an edge (which can only shorten the straight line).
				dt := v.Moved.Sub(p.Moved).Seconds()
				dLat, dLng := metersToDegrees(v.Lat)
				m := math.Hypot((v.Lat-p.Lat)/dLat, (v.Lng-p.Lng)/dLng)
				if m > maxKmh/3.6*dt*1.01+1 {
					t.Fatalf("%s moved %.0f m in %.0f s", v.ID, m, dt)
				}
			}
			last[v.ID] = v
		}
	}
	if len(last) != 50 {
		t.Errorf("%d vehicles updated, want 50", len(last))
	}
}

func TestResultCalculations(t *testing.T) {
	base := time.Unix(0, 0)
	r := NewRecorder(base, time.Minute)
	for i := range 1000 {
		s := Sent{Scheduled: base, Sent: base.Add(time.Millisecond)}
		r.Record(s, base.Add(time.Duration(i+1)*time.Millisecond), "")
	}
	r.Record(Sent{Scheduled: base, Sent: base}, base.Add(time.Second), "Unavailable")
	r.Record(Sent{Scheduled: base, Sent: base}, base.Add(2*time.Minute), "") // beyond the range
	p := Summarize(r.FromScheduled)
	// 1,002 values: 1 to 1,000 ms, the failed call at 1,000 ms (a failure counts with the
	// time it took), and one clamped at 60 s. The median is the 501st; values read back
	// within the histograms' 0.1% precision.
	near := func(got, want float64) bool { return math.Abs(got-want) <= want*0.001 }
	if p.Count != 1002 || !near(p.P50, 501) || !near(p.P99, 992) || !near(p.P999, 1000) {
		t.Errorf("got %+v", p)
	}
	if p.Max < 59_000 || r.Clamped != 2 { // the 2-minute value, clamped in both histograms
		t.Errorf("max %v, clamped %d", p.Max, r.Clamped)
	}
	if r.Errors["Unavailable"] != 1 || r.Lag.TotalCount() != 1002 {
		t.Errorf("errors %v, lag count %d", r.Errors, r.Lag.TotalCount())
	}
	for _, tt := range []struct {
		scheduled, sent int
		valid           bool
	}{{1000, 1000, true}, {1000, 990, true}, {1000, 989, false}, {0, 0, true}} {
		got := CompareRates(tt.scheduled, tt.sent, 10*time.Second)
		if got.Valid != tt.valid {
			t.Errorf("%d of %d: valid %v, want %v (%+v)", tt.sent, tt.scheduled, got.Valid, tt.valid, got)
		}
	}
}
