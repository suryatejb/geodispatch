package loadgen

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

func gapsOf(offsets []time.Duration) []float64 {
	gaps := make([]float64, 0, len(offsets))
	last := time.Duration(0)
	for _, off := range offsets {
		gaps = append(gaps, (off - last).Seconds())
		last = off
	}
	return gaps
}

// exponentialDistance is the Kolmogorov-Smirnov statistic against an exponential
// distribution with the given rate, scaled by the square root of the sample size. If the
// gaps really are exponential, it stays below 1.95 in 999 of 1,000 samples.
func exponentialDistance(gaps []float64, rate float64) float64 {
	g := slices.Clone(gaps)
	slices.Sort(g)
	n, worst := float64(len(g)), 0.0
	for i, x := range g {
		want := 1 - math.Exp(-rate*x)
		worst = max(worst, math.Abs(want-float64(i)/n), math.Abs(float64(i+1)/n-want))
	}
	return worst * math.Sqrt(n)
}

// correlation is that between each gap and the next: about 0 if they are independent.
func correlation(gaps []float64) float64 {
	mean := 0.0
	for _, x := range gaps {
		mean += x / float64(len(gaps))
	}
	var cov, variance float64
	for i, x := range gaps {
		variance += (x - mean) * (x - mean)
		if i > 0 {
			cov += (x - mean) * (gaps[i-1] - mean)
		}
	}
	return cov / variance
}

const ksLimit = 1.95

func TestPoissonScheduleHasTheRateAndGapsItShould(t *testing.T) {
	const rate = 2000.0
	length := 100 * time.Second
	for seed := range uint64(5) {
		offsets := PoissonSchedule(Profile{Base: rate, Length: length}, rand.New(rand.NewPCG(seed, 4)))
		// The number of requests has standard deviation sqrt(200,000), 0.22% of the mean.
		want := rate * length.Seconds()
		if math.Abs(float64(len(offsets))-want) > 4*math.Sqrt(want) {
			t.Errorf("seed %d: %d requests, want %.0f within 4 standard deviations", seed, len(offsets), want)
		}
		if !slices.IsSorted(offsets) || offsets[len(offsets)-1] >= length {
			t.Errorf("seed %d: times out of order or after the end", seed)
		}
		gaps := gapsOf(offsets)
		if d := exponentialDistance(gaps, rate); d > ksLimit {
			t.Errorf("seed %d: gaps are not exponential: distance %.2f, limit %.2f", seed, d, ksLimit)
		}
		if c := correlation(gaps); math.Abs(c) > 4/math.Sqrt(float64(len(gaps))) {
			t.Errorf("seed %d: gaps depend on each other: correlation %.4f", seed, c)
		}
	}
}

// The gap test must reject schedules that aren't Poisson, or it shows nothing.
func TestGapTestRejectsOtherSchedules(t *testing.T) {
	const rate = 2000.0
	p := Profile{Base: rate, Length: 10 * time.Second}
	rng := rand.New(rand.NewPCG(1, 1))
	uniformGaps := make([]float64, 20_000) // random, with the right mean, but not exponential
	for i := range uniformGaps {
		uniformGaps[i] = rng.Float64() * 2 / rate
	}
	for name, gaps := range map[string][]float64{
		"evenly spaced": gapsOf(Schedule(p)),
		"uniform gaps":  uniformGaps,
		"rate 5% off":   gapsOf(PoissonSchedule(Profile{Base: rate * 1.05, Length: p.Length}, rng)),
	} {
		if d := exponentialDistance(gaps, rate); d <= ksLimit {
			t.Errorf("%s passed as Poisson: distance %.2f", name, d)
		}
	}
}

func TestPoissonScheduleComesFromTheSeed(t *testing.T) {
	p := Profile{Base: 500, Length: 10 * time.Second}
	draw := func(seed uint64) []time.Duration { return PoissonSchedule(p, rand.New(rand.NewPCG(seed, 4))) }
	if !slices.Equal(draw(1), draw(1)) {
		t.Error("the same seed gave two schedules")
	}
	if slices.Equal(draw(1), draw(2)) {
		t.Error("two seeds gave the same schedule")
	}
	if got := PoissonSchedule(Profile{Base: 0, Length: time.Second}, rng0()); len(got) != 0 {
		t.Errorf("rate 0 scheduled %d requests", len(got))
	}
}

// In a rush hour, each quarter of the run gets the number of requests its rate calls for.
func TestPoissonScheduleFollowsTheRushHour(t *testing.T) {
	p := Profile{Base: 500, Peak: 1500, RushHour: true, Length: 80 * time.Second}
	var quarters [4]float64
	for _, off := range PoissonSchedule(p, rand.New(rand.NewPCG(9, 9))) {
		quarters[int(4*off/p.Length)]++
	}
	for i, want := range [4]float64{20_000, 30_000, 30_000, 20_000} {
		if math.Abs(quarters[i]-want) > 4*math.Sqrt(want) {
			t.Errorf("quarter %d has %.0f requests, want about %.0f", i+1, quarters[i], want)
		}
	}
}

// The 99% rule holds for Poisson arrivals too: a generator that keeps up is valid, and
// one that needs twice the time it has is not.
func TestValidityRuleAppliesToPoissonArrivals(t *testing.T) {
	offsets := PoissonSchedule(Profile{Base: 100, Length: 60 * time.Second}, rand.New(rand.NewPCG(5, 4)))
	for _, tt := range []struct {
		service time.Duration
		valid   bool
	}{{time.Millisecond, true}, {20 * time.Millisecond, false}} {
		clock := &fakeClock{now: time.Unix(1000, 0)}
		slots := make(chan struct{}, 1)
		d := Dispatcher{Clock: clock, Slots: slots, Launch: func(f func()) { f() }}
		res := d.Run(clock.now, clock.now.Add(60*time.Second), offsets, func(Sent) {
			clock.Sleep(tt.service)
			<-slots
		})
		got := CompareRates(len(offsets), res.Sent, 60*time.Second)
		if got.Valid != tt.valid {
			t.Errorf("service time %v: valid %v, want %v (%+v)", tt.service, got.Valid, tt.valid, got)
		}
	}
}
