// Command loadgen sends open-loop load to indexd and writes one JSON result per run, plus
// an HDR histogram log, to the evidence folder (or -out).
//
// A run is valid only if the generator sent at least 99% of what it scheduled, for every
// stream; the result says so in "valid". Latency is measured from each request's
// scheduled time ("from_scheduled"); "from_sent" is kept to show what a generator that
// ignores its own delays would report.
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
	"runtime/debug"
	"strings"
	"time"

	"github.com/HdrHistogram/hdrhistogram-go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pb "github.com/suryatejb/geodispatch/api/geodispatch/v1"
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

// StreamResult is what was measured for one RPC.
type StreamResult struct {
	Rates         loadgen.Rates       `json:"rates"`
	FromScheduled loadgen.Percentiles `json:"latency_from_scheduled"`
	FromSent      loadgen.Percentiles `json:"latency_from_sent"`
	GeneratorLag  loadgen.Percentiles `json:"generator_lag"`
	MaxLatenessMs float64             `json:"max_send_lateness_ms"`
	ServerSide    *loadgen.ServerSide `json:"server_side,omitempty"`
	SlotWaits     int                 `json:"in_flight_bound_hits"`
	Unsent        int                 `json:"unsent_at_end"`
	Errors        map[string]int64    `json:"errors"`
	Clamped       int64               `json:"values_beyond_histogram"`
}

// Output is the JSON file of one run.
type Output struct {
	Config      Config                  `json:"config"`
	Valid       bool                    `json:"valid"`
	Started     time.Time               `json:"started"`
	GitCommit   string                  `json:"git_commit"`
	GoVersion   string                  `json:"go_version"`
	CPUAffinity string                  `json:"cpu_affinity"`
	NumCPU      int                     `json:"gomaxprocs"`
	Streams     map[string]StreamResult `json:"streams"`
	HDRLog      string                  `json:"hdr_log_file"`
	MutexProf   string                  `json:"mutex_profile_file,omitempty"`
}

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
	c.K = uint32(*k) //nolint:gosec // G115: checked below
	if duration <= 0 || warmup < 0 || warmup >= duration || *k < 1 || *k > 100 || c.BatchSize < 1 || c.Vehicles < 1 || c.MaxInFlight < 1 {
		log.Fatal("need -duration > -warmup >= 0, 1 <= -k <= 100, and positive -batch, -vehicles, -max-in-flight")
	}
	if mutexProfile && metricsURL == "" {
		log.Fatal("-mutex-profile needs -metrics")
	}
	if c.Arrivals != "even" && c.Arrivals != "poisson" {
		log.Fatalf("-arrivals must be even or poisson, not %q", c.Arrivals)
	}
	c.Duration, c.Warmup = duration.String(), warmup.String()
	dir, err := outputDir(out)
	if err != nil {
		log.Fatal(err)
	}
	valid, path, err := run(c, duration, warmup, dir, metricsURL, mutexProfile)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("result:", path)
	if !valid {
		fmt.Println("INVALID RUN: the generator sent less than 99% of its schedule; don't use these numbers")
		os.Exit(3)
	}
	fmt.Println("valid run")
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

func run(c Config, duration, warmup time.Duration, dir, metricsURL string, mutexProfile bool) (bool, string, error) {
	conn, err := grpc.NewClient(c.Target, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return false, "", err
	}
	defer func() { _ = conn.Close() }()

	rng := rand.New(rand.NewPCG(c.Seed, 1))
	box := loadgen.GeoPulseBox
	vehicleSpots, err := loadgen.NewHotSpots(box, loadgen.HotSpotConfig{Count: c.HotSpots, Exponent: c.ZipfExponent, Fraction: c.VehicleHotFrac, SpreadM: c.HotSpreadM}, rng)
	if err != nil {
		return false, "", err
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
	schedule := func(rate float64, stream uint64) []time.Duration {
		if c.Arrivals == "poisson" {
			return loadgen.PoissonSchedule(profile(rate), rand.New(rand.NewPCG(c.Seed, stream)))
		}
		return loadgen.Schedule(profile(rate))
	}
	streams := []*loadgen.Stream{
		{
			Name:     "UpdateLocations",
			Offsets:  schedule(c.UpdateRate/float64(c.BatchSize), 3),
			Send:     loadgen.UpdateSender(pb.NewLocationServiceClient(conn), fleet, c.BatchSize),
			Recorder: loadgen.NewRecorder(),
		},
		{
			Name:     "FindNearest",
			Offsets:  schedule(c.QueryRate, 4),
			Send:     loadgen.QuerySender(pb.NewQueryServiceClient(conn), &querySpots, rand.New(rand.NewPCG(c.Seed, 2)), c.K),
			Recorder: loadgen.NewRecorder(),
		},
	}
	name := fmt.Sprintf("loadgen-%s-%s", start.UTC().Format("20060102T150405Z"), c.Label)
	serverTimes := func() (map[string]loadgen.ServerSide, error) { return nil, nil }
	if metricsURL != "" {
		serverTimes = loadgen.WatchServer(metricsURL, start.Add(warmup))
	}
	profileDone := func() error { return nil }
	if mutexProfile {
		profileDone = loadgen.SaveMutexProfile(metricsURL, start.Add(warmup), duration-warmup, filepath.Join(dir, name+"-mutex.pb.gz"))
	}
	loadgen.Run(context.Background(), start, duration, warmup, 10*time.Second, c.MaxInFlight, streams)
	server, err := serverTimes()
	if err != nil {
		return false, "", err
	}
	if err := profileDone(); err != nil {
		return false, "", err
	}

	o := Output{
		Config: c, Valid: true, Started: start.UTC(), GitCommit: gitCommit(), GoVersion: runtime.Version(),
		CPUAffinity: cpuAffinity(), NumCPU: runtime.GOMAXPROCS(0), Streams: map[string]StreamResult{},
	}
	if mutexProfile {
		o.MutexProf = name + "-mutex.pb.gz"
	}
	o.HDRLog = name + ".hlog"
	logFile, err := os.Create(filepath.Join(dir, o.HDRLog)) //nolint:gosec // G304: the directory is chosen by whoever runs this
	if err != nil {
		return false, "", err
	}
	defer func() { _ = logFile.Close() }()
	lw := hdrhistogram.NewHistogramLogWriter(logFile)
	if err := lw.OutputComment("[GeoDispatch loadgen: microseconds, tags name the stream and measure]"); err != nil {
		return false, "", err
	}
	for _, s := range streams {
		res, scheduled, sent := s.Outcome()
		rates := loadgen.CompareRates(scheduled, sent, duration-warmup)
		rec := s.Recorder
		o.Streams[s.Name] = StreamResult{
			Rates: rates, FromScheduled: loadgen.Summarize(rec.FromScheduled), FromSent: loadgen.Summarize(rec.FromSent),
			GeneratorLag: loadgen.Summarize(rec.Lag), MaxLatenessMs: float64(res.MaxLateness.Microseconds()) / 1000,
			SlotWaits: res.SlotWaits, Unsent: res.Unsent, Errors: rec.Errors, Clamped: rec.Clamped,
		}
		if t, ok := server[s.Name]; ok {
			r := o.Streams[s.Name]
			r.ServerSide = &t
			o.Streams[s.Name] = r
		}
		o.Valid = o.Valid && rates.Valid
		for tag, h := range map[string]*hdrhistogram.Histogram{"from_scheduled": rec.FromScheduled, "from_sent": rec.FromSent, "generator_lag": rec.Lag} {
			h.SetTag(s.Name + "." + tag)
			h.SetStartTimeMs(start.Add(warmup).UnixMilli())
			h.SetEndTimeMs(start.Add(duration).UnixMilli())
			if err := lw.OutputIntervalHistogram(h); err != nil {
				return false, "", err
			}
		}
	}
	data, err := json.MarshalIndent(o, "", "  ")
	if err != nil {
		return false, "", err
	}
	path := filepath.Join(dir, name+".json")
	return o.Valid, path, os.WriteFile(path, append(data, '\n'), 0o600)
}

// gitCommit is the commit the binary was built from, as Go records it at build time.
func gitCommit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	rev, dirty := "unknown", false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if dirty {
		rev += " (with uncommitted changes)"
	}
	return rev
}

// cpuAffinity is the set of CPUs this process may run on (Linux), as taskset left it.
func cpuAffinity() string {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return "unknown"
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "Cpus_allowed_list:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return "unknown"
}
