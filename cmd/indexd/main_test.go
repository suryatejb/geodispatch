//go:build !windows

// These tests stop indexd with SIGTERM, which Windows can't send to a process; CI and the
// local builds run on Linux.

package main

import (
	"bufio"
	"context"
	"flag"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/suryatejb/geodispatch/api/geodispatch/v1"
)

// TestSmoke builds the real binary, runs it on 127.0.0.1 with ports the system picks,
// sends a few updates and a query, reads /metrics, and stops it with SIGTERM.
func TestSmoke(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	bin := filepath.Join(t.TempDir(), "indexd")
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cmd := exec.CommandContext(ctx, bin, "-listen", "127.0.0.1:0", "-metrics", "127.0.0.1:0")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() }) // in case the test fails before stopping it
	lines := bufio.NewScanner(stdout)
	if !lines.Scan() {
		t.Fatal("no startup line")
	}
	m := regexp.MustCompile(`grpc=(127\.0\.0\.1:\d+) metrics=(127\.0\.0\.1:\d+)`).FindStringSubmatch(lines.Text())
	if m == nil {
		t.Fatalf("unexpected startup line %q", lines.Text())
	}

	conn, err := grpc.NewClient(m[1], grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	h, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil || h.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("health: %v, %v", h, err)
	}
	var updates []*pb.LocationUpdate
	for i, id := range []string{"a", "b", "c"} {
		updates = append(updates, &pb.LocationUpdate{
			VehicleId: id, Seq: 1, Lat: proto.Float64(40.75 + float64(i)*0.001), Lng: proto.Float64(-73.96), SpeedKmh: 20, EventTime: timestamppb.Now(),
		})
	}
	resp, err := pb.NewLocationServiceClient(conn).UpdateLocations(ctx, &pb.UpdateLocationsRequest{Updates: updates})
	if err != nil || resp.GetApplied() != 3 {
		t.Fatalf("update: %v, %v", resp, err)
	}
	found, err := pb.NewQueryServiceClient(conn).FindNearest(ctx, &pb.FindNearestRequest{Lat: proto.Float64(40.75), Lng: proto.Float64(-73.96), K: 2})
	if err != nil || len(found.GetVehicles()) != 2 || found.GetVehicles()[0].GetVehicleId() != "a" {
		t.Fatalf("query: %v, %v", found, err)
	}

	wants := []string{
		"geodispatch_updates_applied_total 3",
		"geodispatch_vehicles_indexed 3",
		`geodispatch_rpc_duration_seconds_count{code="OK",method="/geodispatch.v1.QueryService/FindNearest"} 1`,
	}
	// gRPC times a call just after sending its reply, so the query's time can reach
	// /metrics a moment after the reply reaches this test: read it again until it does, for
	// up to 5 s.
	var body string
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		body = metricsText(ctx, t, "http://"+m[2]+"/metrics")
		if containsAll(body, wants) || time.Now().After(deadline) {
			break
		}
	}
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	var rest []string
	for lines.Scan() {
		rest = append(rest, lines.Text())
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("exit after SIGTERM: %v (output %q)", err, rest)
	}
	if len(rest) == 0 || rest[len(rest)-1] != "indexd: stopped" {
		t.Errorf("no clean shutdown: %q", rest)
	}
}

// TestFaultInjectionOnlyWithItsTag checks that the faults exist in a build with the
// faultinject tag and in no other build.
func TestFaultInjectionOnlyWithItsTag(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	symbols := func(tags ...string) string {
		bin := filepath.Join(t.TempDir(), "indexd")
		args := append([]string{"build", "-o", bin}, tags...)
		if out, err := exec.CommandContext(ctx, "go", append(args, ".")...).CombinedOutput(); err != nil {
			t.Fatalf("build %v: %v\n%s", tags, err, out)
		}
		out, err := exec.CommandContext(ctx, "go", "tool", "nm", bin).CombinedOutput()
		if err != nil {
			t.Fatalf("nm: %v", err)
		}
		return string(out)
	}
	normal, tagged := symbols(), symbols("-tags", "faultinject")
	for _, sym := range []string{"main.pauseRequests", "index.(*Index).HoldReadLock"} {
		if strings.Contains(normal, sym) {
			t.Errorf("a normal build contains the fault injection %s", sym)
		}
		if !strings.Contains(tagged, sym) {
			t.Errorf("the faultinject build lacks %s, so the check above proves nothing", sym)
		}
	}
}

// Nothing is reachable from other machines unless asked for.
func TestDefaultsAreLoopback(t *testing.T) {
	o := defineFlags(flag.NewFlagSet("indexd", flag.ContinueOnError))
	for name, addr := range map[string]string{"listen": o.listen, "metrics": o.metrics} {
		if !strings.HasPrefix(addr, "127.0.0.1:") {
			t.Errorf("-%s defaults to %q, not 127.0.0.1", name, addr)
		}
	}
}

// On SIGTERM, health checks see NOT_SERVING while the server still answers, for as long
// as -shutdown-drain says, and then it stops cleanly.
func TestShutdownReportsNotServingFirst(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	bin := filepath.Join(t.TempDir(), "indexd")
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cmd := exec.CommandContext(ctx, bin, "-listen", "127.0.0.1:0", "-metrics", "127.0.0.1:0", "-shutdown-drain", "2s")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	lines := bufio.NewScanner(stdout)
	if !lines.Scan() {
		t.Fatal("no startup line")
	}
	m := regexp.MustCompile(`grpc=(127\.0\.0\.1:\d+)`).FindStringSubmatch(lines.Text())
	if m == nil {
		t.Fatalf("unexpected startup line %q", lines.Text())
	}
	conn, err := grpc.NewClient(m[1], grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	watch, err := healthpb.NewHealthClient(conn).Watch(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if first, err := watch.Recv(); err != nil || first.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("first status: %v, %v", first, err)
	}
	signalled := time.Now()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	next, err := watch.Recv()
	if err != nil || next.GetStatus() != healthpb.HealthCheckResponse_NOT_SERVING {
		t.Fatalf("after SIGTERM: %v, %v; want NOT_SERVING", next, err)
	}
	// While draining, calls are still answered.
	if _, err := pb.NewQueryServiceClient(conn).FindNearest(ctx, &pb.FindNearestRequest{Lat: proto.Float64(40.75), Lng: proto.Float64(-73.96), K: 1}); err != nil {
		t.Errorf("a call during the drain failed: %v", err)
	}
	var rest []string
	for lines.Scan() {
		rest = append(rest, lines.Text())
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("exit after SIGTERM: %v (output %q)", err, rest)
	}
	if took := time.Since(signalled); took < 2*time.Second {
		t.Errorf("stopped %v after SIGTERM, before the 2 s drain was over", took)
	}
	if len(rest) == 0 || rest[len(rest)-1] != "indexd: stopped" {
		t.Errorf("no clean shutdown: %q", rest)
	}
}

// metricsText returns the body of one GET of url.
func metricsText(ctx context.Context, t *testing.T, url string) string {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func containsAll(s string, parts []string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}
