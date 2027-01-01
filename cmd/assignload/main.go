// Command assignload sends open-loop assignments to an assignd replica and writes one
// JSON result per run, plus an HDR histogram log, to the evidence folder (or -out).
//
// Before the run it registers -vehicles vehicles as available. Each scheduled request is
// one ride: an Assign of a free vehicle to a new rider, with a new idempotency key; once
// it is answered OK, the ride is completed at once in the background, and the vehicle is
// free again. Only the Assign is measured, from its scheduled time ("from_scheduled");
// the completes are counted in "rides". Each ride is two commands to the group, and the
// completes are not bounded by -max-in-flight: "notes" in the result says what each
// number includes.
//
// A run is valid only if the generator sent at least 99% of what it scheduled in the
// measured window, every measured assign was answered OK, no assign found every vehicle
// in a ride, every ride was completed, every vehicle was free at the end, the election
// check ran and found no election, and the replica reported its own Assign times. The
// election check reads the replica's Raft term and leadership, from -metrics, at both
// ends of the measured window: a change in either means an election. So a run without
// -metrics is invalid, and so is one against a server that serves neither gauge
// ("raft_checks": "not served") or one gauge only, or either as NaN, at either end
// ("incomplete"). The result says so in "valid", and lists what failed in
// "invalid_because".
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/HdrHistogram/hdrhistogram-go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pb "github.com/suryatejb/geodispatch/api/geodispatch/v1"
	"github.com/suryatejb/geodispatch/internal/buildinfo"
	"github.com/suryatejb/geodispatch/internal/loadgen"
)

// Config is every setting of a run; it goes into the result unchanged.
type Config struct {
	Target      string  `json:"target"`
	Seed        uint64  `json:"seed"`
	Vehicles    int     `json:"vehicles"`
	Rate        float64 `json:"assign_rate_per_sec"`
	Duration    string  `json:"duration"`
	Warmup      string  `json:"warmup"`
	MaxInFlight int     `json:"max_in_flight"`
	Arrivals    string  `json:"arrivals"`
	Label       string  `json:"label"`
	Note        string  `json:"note"`
}

// Output is the JSON file of one run.
type Output struct {
	Config         Config                `json:"config"`
	Valid          bool                  `json:"valid"`
	InvalidBecause []string              `json:"invalid_because"`
	Started        time.Time             `json:"started"`
	RunID          string                `json:"run_id"` // in every vehicle, rider and key
	GitCommit      string                `json:"git_commit"`
	GoVersion      string                `json:"go_version"`
	CPUAffinity    string                `json:"cpu_affinity"`
	NumCPU         int                   `json:"gomaxprocs"`
	SetUp          string                `json:"vehicle_setup_time"`
	Server         *loadgen.ServerReport `json:"server,omitempty"`
	Assign         AssignResult          `json:"assign"`
	Rides          RidesResult           `json:"rides"`
	HDRLog         string                `json:"hdr_log_file"`
	Notes          []string              `json:"notes"`
}

// RidesResult is what happened to the rides, and the completes' rate in the measured
// window, next to the assigns'.
type RidesResult struct {
	loadgen.RideReport
	CompletedInWindow  int64   `json:"completed_in_window"`
	CompletesPerSecond float64 `json:"completes_per_second_in_window"`
}

// notes says what the numbers include; it goes into every result.
var notes = []string{
	"Each ride is two commands to the group: the measured Assign, and a Complete sent in the background once the Assign is answered OK. The Completes are not bounded by max_in_flight, and compete with the Assigns: assign_rate_per_sec is half the commands per second.",
	"server.histograms' commit time covers every command in the window, Assigns and Completes alike.",
	"server is read from the end of the warm-up (read_from) to after the run's drain and its Completes (read_to): later than the client's window, which ends at the run's duration.",
	"An assign that found no free vehicle is refused at once, without a call, and counts as sent in rates and sent_per_second; any such assign makes the run invalid.",
}

// AssignResult is what was measured for the assigns.
type AssignResult struct {
	Rates         loadgen.Rates       `json:"rates"`
	FromScheduled loadgen.Percentiles `json:"latency_from_scheduled"`
	FromSent      loadgen.Percentiles `json:"latency_from_sent"`
	GeneratorLag  loadgen.Percentiles `json:"generator_lag"`
	// These are for the measured window only.
	MaxLatenessMs float64          `json:"max_send_lateness_ms"`
	SlotWaits     int              `json:"in_flight_bound_hits"`
	Unsent        int64            `json:"unsent_at_end"`
	Unfinished    int64            `json:"unfinished"`
	Censored      int64            `json:"censored"`
	Errors        map[string]int64 `json:"errors"`
	Clamped       int64            `json:"values_beyond_histogram"`
	// Per second of the whole run, warm-up included: assigns due, sent, and answered OK.
	ScheduledPerSecond []int               `json:"scheduled_per_second"`
	SentPerSecond      []int               `json:"sent_per_second"`
	OKPerSecond        []int               `json:"ok_replies_per_second"`
	ServerSide         *loadgen.ServerSide `json:"server_side,omitempty"`
}

// Each request's deadline, how long to wait for replies after the last send, and for
// the completes after that.
const (
	requestTimeout  = 10 * time.Second
	drain           = requestTimeout + 5*time.Second
	completeTimeout = 10 * time.Second
	setUpTimeout    = 2 * time.Minute
)

func main() {
	var c Config
	var duration, warmup time.Duration
	var out, metricsURL string
	flag.StringVar(&c.Target, "target", "127.0.0.1:50061", "assignd gRPC address")
	flag.Uint64Var(&c.Seed, "seed", 1, "random seed of the schedule")
	flag.IntVar(&c.Vehicles, "vehicles", 2000, "vehicles registered for the run; each is in at most one ride at a time")
	flag.Float64Var(&c.Rate, "rate", 500, "assigns per second")
	flag.DurationVar(&duration, "duration", 0, "run length, warm-up included (required)")
	flag.DurationVar(&warmup, "warmup", 10*time.Second, "start of the run left out of the results")
	flag.IntVar(&c.MaxInFlight, "max-in-flight", 256, "most assigns in flight")
	flag.StringVar(&c.Arrivals, "arrivals", "even", "request timing: even (evenly spaced) or poisson (random, from the seed)")
	flag.StringVar(&metricsURL, "metrics", "", "the target's metrics URL, needed for a valid run: its own call, commit and snapshot times go into the result, and its Raft term and leadership are checked for an election")
	flag.StringVar(&c.Label, "label", "run", "name used in the output file names")
	flag.StringVar(&c.Note, "note", "", "free text stored in the result, e.g. where the replicas and the generator ran")
	flag.StringVar(&out, "out", "", "output directory (default: $GEODISPATCH_EVIDENCE, else %LOCALAPPDATA%/geodispatch/evidence/<date>)")
	flag.Parse()
	if err := check(c, duration, warmup); err != nil {
		log.Fatal(err)
	}
	c.Duration, c.Warmup = duration.String(), warmup.String()
	dir, err := outputDir(out)
	if err != nil {
		log.Fatal(err)
	}
	problems, path, err := run(c, duration, warmup, dir, metricsURL)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("result:", path)
	if len(problems) > 0 {
		fmt.Println("INVALID RUN; don't use these numbers:")
		for _, p := range problems {
			fmt.Println("  " + p)
		}
		os.Exit(3)
	}
	fmt.Println("valid run")
}

// check refuses settings that can't give a meaningful run.
func check(c Config, duration, warmup time.Duration) error {
	switch {
	case duration <= 0 || warmup < 0 || warmup >= duration:
		return errors.New("need -duration > -warmup >= 0")
	case !(c.Rate > 0) || math.IsInf(c.Rate, 1):
		return fmt.Errorf("-rate must be a positive number, got %v", c.Rate)
	case c.Vehicles < 1:
		return errors.New("-vehicles must be positive")
	case c.MaxInFlight < 1:
		return errors.New("-max-in-flight must be positive")
	case c.Arrivals != "even" && c.Arrivals != "poisson":
		return fmt.Errorf("-arrivals must be even or poisson, not %q", c.Arrivals)
	}
	return (loadgen.Profile{Base: c.Rate, Peak: c.Rate, Length: duration}).Validate()
}

func outputDir(flagValue string) (string, error) {
	dir := flagValue
	if dir == "" {
		dir = os.Getenv("GEODISPATCH_EVIDENCE")
	}
	if dir == "" {
		if base := os.Getenv("LOCALAPPDATA"); base != "" {
			dir = filepath.Join(base, "geodispatch", "evidence", time.Now().Format(time.DateOnly))
		}
	}
	if dir == "" {
		return "", errors.New("no output directory: set -out or GEODISPATCH_EVIDENCE")
	}
	return dir, os.MkdirAll(dir, 0o750) //nolint:gosec // G703: whoever runs this chooses the directory
}

func run(c Config, duration, warmup time.Duration, dir, metricsURL string) ([]string, string, error) {
	conn, err := grpc.NewClient(c.Target, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = conn.Close() }()
	client := pb.NewAssignmentServiceClient(conn)

	// The run's ID goes into every vehicle, rider and key, so that runs against the same
	// group don't meet.
	runID := fmt.Sprintf("%s-%x", time.Now().UTC().Format("20060102T150405Z"), rand.Uint32()) //nolint:gosec // G404: a name, not a secret
	setUpCtx, cancel := context.WithTimeout(context.Background(), setUpTimeout)
	setUpStart := time.Now()
	rides, err := loadgen.SetUpVehicles(setUpCtx, client, c.Vehicles, runID, completeTimeout)
	cancel()
	if err != nil {
		return nil, "", err
	}
	setUp := time.Since(setUpStart)

	start := time.Now().Add(time.Second)    // time to set up before the first request
	rng := rand.New(rand.NewPCG(c.Seed, 5)) //nolint:gosec // G404: seeded on purpose, so that a run can be repeated
	profile := loadgen.Profile{Base: c.Rate, Peak: c.Rate, Length: duration}
	var offsets []time.Duration
	if c.Arrivals == "poisson" {
		offsets, err = loadgen.PoissonSchedule(profile, rng)
	} else {
		offsets, err = loadgen.Schedule(profile, rng.Float64())
	}
	if err != nil {
		return nil, "", err
	}
	stream := &loadgen.Stream{Name: "Assign", Offsets: offsets, Send: rides.Send, Recorder: loadgen.NewRecorder(start, duration)}
	serverReport := func() (loadgen.ServerReport, error) { return loadgen.ServerReport{}, nil }
	if metricsURL != "" {
		serverReport = loadgen.WatchServer(metricsURL, start.Add(warmup))
	}
	loadgen.Run(context.Background(), loadgen.RunConfig{
		Start: start, Length: duration, Warmup: warmup,
		RequestTimeout: requestTimeout, Drain: drain, MaxInFlight: c.MaxInFlight,
	}, []*loadgen.Stream{stream})
	completesEnded := rides.Wait(completeTimeout + 5*time.Second)
	server, err := serverReport()
	if err != nil {
		return nil, "", err
	}

	window := duration - warmup
	inWindow, perSecond := completesInWindow(rides.CompletedBetween, start, warmup, duration)
	o := Output{
		Config: c, Started: start.UTC(), RunID: runID, GitCommit: buildinfo.Commit(),
		GoVersion: runtime.Version(), CPUAffinity: buildinfo.CPUAffinity(), NumCPU: runtime.GOMAXPROCS(0),
		SetUp: setUp.String(), Notes: notes,
		Rides: RidesResult{RideReport: rides.Report(), CompletedInWindow: inWindow, CompletesPerSecond: perSecond},
	}
	if metricsURL != "" {
		o.Server = &server
	}
	res, scheduled, sent := stream.Outcome()
	rates := loadgen.CompareRates(scheduled, sent, window)
	rec := stream.Recorder // Run has returned, so nothing writes to it any more
	o.Assign = AssignResult{
		Rates: rates, FromScheduled: loadgen.Summarize(rec.FromScheduled), FromSent: loadgen.Summarize(rec.FromSent),
		GeneratorLag: loadgen.Summarize(rec.Lag), MaxLatenessMs: float64(res.MaxLateness) / float64(time.Millisecond),
		SlotWaits: res.SlotWaits, Unsent: rec.Unsent, Unfinished: rec.Unfinished, Censored: rec.Censored,
		Errors: rec.Errors, Clamped: rec.Clamped,
		ScheduledPerSecond: loadgen.PerSecond(offsets, duration), SentPerSecond: res.SentPerSecond, OKPerSecond: rec.OKPerSecond,
	}
	if t, ok := server.Times["Assign"]; ok {
		o.Assign.ServerSide = &t
	}
	o.InvalidBecause = invalidBecause(o.Server, loadgen.Problems("Assign", rates, rec), completesEnded, o.Rides.RideReport)

	name := fmt.Sprintf("assignload-%s-%s", start.UTC().Format("20060102T150405Z"), c.Label)
	o.HDRLog = name + ".hlog"
	if err := writeHDRLog(filepath.Join(dir, o.HDRLog), rec, start, warmup, duration); err != nil {
		return nil, "", err
	}
	o.Valid = len(o.InvalidBecause) == 0
	data, err := json.MarshalIndent(o, "", "  ")
	if err != nil {
		return nil, "", err
	}
	path := filepath.Join(dir, name+".json")
	return o.InvalidBecause, path, os.WriteFile(path, append(data, '\n'), 0o600)
}

// invalidBecause lists every reason the run is invalid: no server report (no -metrics),
// the server's problems, an election check not done, no Assign times from the server,
// the assigns' problems, completes still running, and the rides'.
func invalidBecause(server *loadgen.ServerReport, assign []string, completesEnded bool, rides loadgen.RideReport) []string {
	out := []string{}
	if server == nil {
		out = append(out, "no -metrics: the election check did not run, and the server's own Assign times were not read")
	} else {
		out = append(out, server.Problems()...)
		// The run counts only if the election check was done: any other state fails it.
		switch server.RaftChecks {
		case "done":
		case "not served":
			out = append(out, "the server serves neither geodispatch_raft_term nor geodispatch_raft_is_leader: the election check did not run")
		case "incomplete": // Problems says so, and what was missing
		default:
			out = append(out, fmt.Sprintf("the election check's state is %q, not done: it did not run", server.RaftChecks))
		}
		if t, ok := server.Times["Assign"]; !ok || !(t.Count > 0) {
			out = append(out, "the server reported no Assign times: none of its Assign calls answered OK was counted in the window")
		}
	}
	out = append(out, assign...)
	if !completesEnded {
		out = append(out, "rides: completes still running when the run gave up on them")
	}
	return append(out, rides.Problems()...)
}

// completesInWindow counts the completes answered in the measured window, from the end
// of the warm-up to the end of the run, through between (Rides.CompletedBetween), and
// gives their rate over the window.
func completesInWindow(between func(from, to time.Time) int64, start time.Time, warmup, duration time.Duration) (int64, float64) {
	n := between(start.Add(warmup), start.Add(duration))
	return n, float64(n) / (duration - warmup).Seconds()
}

func writeHDRLog(path string, rec *loadgen.Recorder, start time.Time, warmup, duration time.Duration) error {
	f, err := os.Create(path) //nolint:gosec // G304: the directory is chosen by whoever runs this
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	lw := hdrhistogram.NewHistogramLogWriter(f)
	if err := lw.OutputComment("[GeoDispatch assignload: microseconds, tags name the measure]"); err != nil {
		return err
	}
	for _, m := range []struct {
		tag string
		h   *hdrhistogram.Histogram
	}{{"from_scheduled", rec.FromScheduled}, {"from_sent", rec.FromSent}, {"generator_lag", rec.Lag}} {
		h := m.h
		h.SetTag("Assign." + m.tag)
		h.SetStartTimeMs(start.Add(warmup).UnixMilli())
		h.SetEndTimeMs(start.Add(duration).UnixMilli())
		if err := lw.OutputIntervalHistogram(h); err != nil {
			return err
		}
	}
	return nil
}
