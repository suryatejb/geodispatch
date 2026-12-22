// Command loadgen sends open-loop load to indexd and writes one JSON result per run, plus
// an HDR histogram log, to the evidence folder (or -out).
//
// A run is valid only if, for every stream, the generator sent at least 99% of what it
// scheduled in the measured window, and every measured request got an OK reply; with
// -metrics, the server must also have rejected no update as invalid. The result says so in
// "valid", and lists what failed in "invalid_because". Latency is measured from each
// request's scheduled time ("from_scheduled"), and includes every measured request: those
// never sent or never answered at the time the run gave up on them, as lower bounds
// ("censored"). "from_sent" is kept to show what a generator that ignores its own delays
// would report.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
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
	Target         string  `json:"target"`
	Seed           uint64  `json:"seed"`
	Vehicles       int     `json:"vehicles"`
	MaxSpeedKmh    float64 `json:"max_speed_kmh"`
	UpdateRate     float64 `json:"update_rate_per_sec"`
	BatchSize      int     `json:"batch_size"`
	QueryRate      float64 `json:"query_rate_per_sec"`
	K              uint32  `json:"k"`
	Duration       string  `json:"duration"`
	Warmup         string  `json:"warmup"`
	MaxInFlight    int     `json:"max_in_flight_per_stream"`
	Arrivals       string  `json:"arrivals"`
	RushHour       bool    `json:"rush_hour"`
	RushPeakFactor float64 `json:"rush_peak_factor"`
	HotSpots       int     `json:"hot_spots"`
	ZipfExponent   float64 `json:"zipf_exponent"`
	VehicleHotFrac float64 `json:"vehicle_hot_fraction"`
	QueryHotFrac   float64 `json:"query_hot_fraction"`
	HotSpreadM     float64 `json:"hot_spot_spread_m"`
	Label          string  `json:"label"`
	Note           string  `json:"note"`
}

// StreamResult is what was measured for one RPC. Rates and per-second counts are in
// calls; see CallUnit.
type StreamResult struct {
	CallUnit      string              `json:"call_unit"`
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
	// WarmupSlotWaits is in_flight_bound_hits during the warm-up.
	WarmupSlotWaits int `json:"warmup_in_flight_bound_hits"`
	// Per second of the whole run, warm-up included (index 0 is the first second):
	// calls due, calls sent, and OK replies received.
	ScheduledPerSecond []int               `json:"scheduled_per_second"`
	SentPerSecond      []int               `json:"sent_per_second"`
	OKPerSecond        []int               `json:"ok_replies_per_second"`
	ServerSide         *loadgen.ServerSide `json:"server_side,omitempty"`
}

// Output is the JSON file of one run.
type Output struct {
	Config         Config                  `json:"config"`
	Valid          bool                    `json:"valid"`
	InvalidBecause []string                `json:"invalid_because"`
	Started        time.Time               `json:"started"`
	GitCommit      string                  `json:"git_commit"`
	GoVersion      string                  `json:"go_version"`
	CPUAffinity    string                  `json:"cpu_affinity"`
	NumCPU         int                     `json:"gomaxprocs"`
	Server         *loadgen.ServerReport   `json:"server,omitempty"`
	Streams        map[string]StreamResult `json:"streams"`
	HDRLog         string                  `json:"hdr_log_file"`
	MutexProf      string                  `json:"mutex_profile_file,omitempty"`
}

// Each request's deadline, and how long to wait for replies after the last send. The
// drain is longer, so that normally every request has ended by its own deadline first.
const (
	requestTimeout = 10 * time.Second
	drain          = requestTimeout + 5*time.Second
)

func main() {
	var c Config
	var duration, warmup time.Duration
	var out, metricsURL string
	var mutexProfile bool
	flag.StringVar(&c.Target, "target", "127.0.0.1:50051", "indexd gRPC address")
	flag.Uint64Var(&c.Seed, "seed", 1, "random seed; the same seed gives the same fleet and query points")
	flag.IntVar(&c.Vehicles, "vehicles", 10_000, "fleet size")
	flag.Float64Var(&c.MaxSpeedKmh, "max-speed", 60, "top vehicle speed, km/h")
	flag.Float64Var(&c.UpdateRate, "update-rate", 10_000, "location updates per second (not batches)")
	flag.IntVar(&c.BatchSize, "batch", 100, "updates per UpdateLocations call")
	flag.Float64Var(&c.QueryRate, "query-rate", 2_000, "FindNearest calls per second")
	k := flag.Uint("k", 10, "vehicles per query")
	flag.DurationVar(&duration, "duration", 0, "run length, warm-up included (required)")
	flag.DurationVar(&warmup, "warmup", 10*time.Second, "start of the run left out of the results")
	flag.IntVar(&c.MaxInFlight, "max-in-flight", 256, "most requests in flight per stream")
	flag.StringVar(&c.Arrivals, "arrivals", "even", "request timing: even (evenly spaced) or poisson (random, from the seed)")
	flag.StringVar(&metricsURL, "metrics", "", "indexd metrics URL; if set, the server's own call times go into the result")
	flag.BoolVar(&mutexProfile, "mutex-profile", false, "save indexd's mutex profile for the measured window (needs -metrics, and indexd -mutex-profile-rate)")
	flag.BoolVar(&c.RushHour, "rush-hour", false, "ramp up to a peak and down again over the run")
	flag.Float64Var(&c.RushPeakFactor, "rush-peak", 2, "peak rate as a multiple of the base rates")
	flag.IntVar(&c.HotSpots, "hot-spots", 12, "number of hot spots")
	flag.Float64Var(&c.ZipfExponent, "zipf", 1.0, "Zipf exponent of hot-spot popularity")
	flag.Float64Var(&c.VehicleHotFrac, "vehicle-hot", 0.5, "share of vehicles placed near hot spots")
	flag.Float64Var(&c.QueryHotFrac, "query-hot", 0.7, "share of queries from near hot spots")
	flag.Float64Var(&c.HotSpreadM, "hot-spread", 300, "spread around a hot spot, meters")
	flag.StringVar(&c.Label, "label", "run", "name used in the output file names")
	flag.StringVar(&c.Note, "note", "", "free text stored in the result, e.g. where server and generator ran")
	flag.StringVar(&out, "out", "", "output directory (default: $GEODISPATCH_EVIDENCE, else %LOCALAPPDATA%/geodispatch/evidence/<date>)")
	flag.Parse()
	c.K = uint32(min(*k, 1000)) // at most 1,000 here; check refuses anything above 100
	if err := check(c, *k, duration, warmup, metricsURL, mutexProfile); err != nil {
		log.Fatal(err)
	}
	c.Duration, c.Warmup = duration.String(), warmup.String()
	dir, err := outputDir(out)
	if err != nil {
		log.Fatal(err)
	}
	problems, path, err := run(c, duration, warmup, dir, metricsURL, mutexProfile)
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
func check(c Config, k uint, duration, warmup time.Duration, metricsURL string, mutexProfile bool) error {
	switch {
	case duration <= 0 || warmup < 0 || warmup >= duration:
		return errors.New("need -duration > -warmup >= 0")
	case k < 1 || k > 100:
		return fmt.Errorf("-k must be 1 to 100, got %d", k)
	case c.BatchSize < 1 || c.BatchSize > 1000:
		return fmt.Errorf("-batch must be 1 to 1,000 (the server's limit), got %d", c.BatchSize)
	case c.Vehicles < c.BatchSize:
		// A batch would hold the same vehicle twice, and the server would drop the copy.
		return fmt.Errorf("-vehicles (%d) must be at least -batch (%d)", c.Vehicles, c.BatchSize)
	case c.MaxInFlight < 1:
		return errors.New("-max-in-flight must be positive")
	case mutexProfile && metricsURL == "":
		return errors.New("-mutex-profile needs -metrics")
	case c.Arrivals != "even" && c.Arrivals != "poisson":
		return fmt.Errorf("-arrivals must be even or poisson, not %q", c.Arrivals)
	case c.RushHour && !(c.RushPeakFactor >= 1):
		return fmt.Errorf("-rush-peak must be at least 1, got %v", c.RushPeakFactor)
	}
	for name, rate := range map[string]float64{"-update-rate": c.UpdateRate, "-query-rate": c.QueryRate} {
		p := loadgen.Profile{Base: rate, Peak: rate * c.RushPeakFactor, RushHour: c.RushHour, Length: duration}
		if err := p.Validate(); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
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

func run(c Config, duration, warmup time.Duration, dir, metricsURL string, mutexProfile bool) ([]string, string, error) {
	conn, err := grpc.NewClient(c.Target, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = conn.Close() }()

	rng := rand.New(rand.NewPCG(c.Seed, 1)) //nolint:gosec // G404: seeded on purpose, so that a run can be repeated
	box := loadgen.GeoPulseBox
	vehicleSpots, err := loadgen.NewHotSpots(box, loadgen.HotSpotConfig{Count: c.HotSpots, Exponent: c.ZipfExponent, Fraction: c.VehicleHotFrac, SpreadM: c.HotSpreadM}, rng)
	if err != nil {
		return nil, "", err
	}
	// Queries come from the same hot spots as the vehicles, in a different share.
	querySpots := *vehicleSpots
	querySpots = loadgen.WithFraction(querySpots, c.QueryHotFrac)
	start := time.Now().Add(time.Second) // time to set up before the first request
	fleet := loadgen.NewFleet(c.Vehicles, box, vehicleSpots, c.MaxSpeedKmh, rng, start)
	profile := func(rate float64) loadgen.Profile {
		return loadgen.Profile{Base: rate, Peak: rate * c.RushPeakFactor, RushHour: c.RushHour, Length: duration}
	}
	// Each stream has its own random source, so changing one rate leaves the other alone.
	// Evenly spaced streams start at a random phase, so they don't line up (see Schedule).
	schedule := func(rate float64, stream uint64) ([]time.Duration, error) {
		rng := rand.New(rand.NewPCG(c.Seed, stream)) //nolint:gosec // G404: seeded on purpose, so that a run can be repeated
		if c.Arrivals == "poisson" {
			return loadgen.PoissonSchedule(profile(rate), rng)
		}
		return loadgen.Schedule(profile(rate), rng.Float64())
	}
	updateOffsets, err := schedule(c.UpdateRate/float64(c.BatchSize), 3)
	if err != nil {
		return nil, "", err
	}
	queryOffsets, err := schedule(c.QueryRate, 4)
	if err != nil {
		return nil, "", err
	}
	streams := []*loadgen.Stream{
		{
			Name:     "UpdateLocations",
			Offsets:  updateOffsets,
			Send:     loadgen.UpdateSender(pb.NewLocationServiceClient(conn), fleet, c.BatchSize),
			Recorder: loadgen.NewRecorder(start, duration),
		},
		{
			Name:     "FindNearest",
			Offsets:  queryOffsets,
			Send:     loadgen.QuerySender(pb.NewQueryServiceClient(conn), &querySpots, rand.New(rand.NewPCG(c.Seed, 2)), c.K), //nolint:gosec // G404: seeded on purpose
			Recorder: loadgen.NewRecorder(start, duration),
		},
	}
	units := map[string]string{
		"UpdateLocations": fmt.Sprintf("calls of %d updates each", c.BatchSize),
		"FindNearest":     "calls of one query each",
	}
	name := fmt.Sprintf("loadgen-%s-%s", start.UTC().Format("20060102T150405Z"), c.Label)
	serverReport := func() (loadgen.ServerReport, error) { return loadgen.ServerReport{}, nil }
	if metricsURL != "" {
		serverReport = loadgen.WatchServer(metricsURL, start.Add(warmup))
	}
	profileDone := func() error { return nil }
	if mutexProfile {
		profileDone = loadgen.SaveMutexProfile(metricsURL, start.Add(warmup), duration-warmup, filepath.Join(dir, name+"-mutex.pb.gz"))
	}
	loadgen.Run(context.Background(), loadgen.RunConfig{
		Start: start, Length: duration, Warmup: warmup,
		RequestTimeout: requestTimeout, Drain: drain, MaxInFlight: c.MaxInFlight,
	}, streams)
	server, err := serverReport()
	if err != nil {
		return nil, "", err
	}
	if err := profileDone(); err != nil {
		return nil, "", err
	}

	o := Output{
		Config: c, InvalidBecause: []string{}, Started: start.UTC(), GitCommit: buildinfo.Commit(), GoVersion: runtime.Version(),
		CPUAffinity: buildinfo.CPUAffinity(), NumCPU: runtime.GOMAXPROCS(0), Streams: map[string]StreamResult{},
	}
	if metricsURL != "" {
		o.Server = &server
		if n := server.Updates["rejected"]; n > 0 {
			o.InvalidBecause = append(o.InvalidBecause, fmt.Sprintf("the server rejected %.0f updates as invalid: the generator sent bad data", n))
		}
	}
	if mutexProfile {
		o.MutexProf = name + "-mutex.pb.gz"
	}
	o.HDRLog = name + ".hlog"
	logFile, err := os.Create(filepath.Join(dir, o.HDRLog)) //nolint:gosec // G304: the directory is chosen by whoever runs this
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = logFile.Close() }()
	lw := hdrhistogram.NewHistogramLogWriter(logFile)
	if err := lw.OutputComment("[GeoDispatch loadgen: microseconds, tags name the stream and measure]"); err != nil {
		return nil, "", err
	}
	for _, s := range streams {
		res, scheduled, sent := s.Outcome()
		rates := loadgen.CompareRates(scheduled, sent, duration-warmup)
		rec := s.Recorder // Run has returned, so nothing writes to it any more
		r := StreamResult{
			CallUnit: units[s.Name], Rates: rates,
			FromScheduled: loadgen.Summarize(rec.FromScheduled), FromSent: loadgen.Summarize(rec.FromSent),
			GeneratorLag: loadgen.Summarize(rec.Lag), MaxLatenessMs: float64(res.MaxLateness) / float64(time.Millisecond),
			SlotWaits: res.SlotWaits, Unsent: rec.Unsent, Unfinished: rec.Unfinished, Censored: rec.Censored,
			Errors: rec.Errors, Clamped: rec.Clamped, WarmupSlotWaits: res.WarmupSlotWaits,
			ScheduledPerSecond: loadgen.PerSecond(s.Offsets, duration), SentPerSecond: res.SentPerSecond,
			OKPerSecond: rec.OKPerSecond,
		}
		if t, ok := server.Times[s.Name]; ok {
			r.ServerSide = &t
		}
		o.Streams[s.Name] = r
		o.InvalidBecause = append(o.InvalidBecause, loadgen.Problems(s.Name, rates, rec)...)
		for tag, h := range map[string]*hdrhistogram.Histogram{"from_scheduled": rec.FromScheduled, "from_sent": rec.FromSent, "generator_lag": rec.Lag} {
			h.SetTag(s.Name + "." + tag)
			h.SetStartTimeMs(start.Add(warmup).UnixMilli())
			h.SetEndTimeMs(start.Add(duration).UnixMilli())
			if err := lw.OutputIntervalHistogram(h); err != nil {
				return nil, "", err
			}
		}
	}
	o.Valid = len(o.InvalidBecause) == 0
	data, err := json.MarshalIndent(o, "", "  ")
	if err != nil {
		return nil, "", err
	}
	path := filepath.Join(dir, name+".json")
	return o.InvalidBecause, path, os.WriteFile(path, append(data, '\n'), 0o600)
}
