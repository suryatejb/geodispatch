//go:build !windows

package main

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// startIndexd builds indexd with the given build flags, starts it on ports the system
// picks, and returns its addresses and the rest of its output. It is killed when the test
// ends, unless the test has stopped it.
func startIndexd(ctx context.Context, t *testing.T, buildFlags []string, flags ...string) (grpcAddr, metricsAddr string, cmd *exec.Cmd, lines *bufio.Scanner) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "indexd")
	build := append(append([]string{"build"}, buildFlags...), "-o", bin, ".")
	if out, err := exec.CommandContext(ctx, "go", build...).CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cmd = exec.CommandContext(ctx, bin, append([]string{"-listen", "127.0.0.1:0", "-metrics", "127.0.0.1:0"}, flags...)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	lines = bufio.NewScanner(stdout)
	for lines.Scan() {
		m := regexp.MustCompile(`grpc=(127\.0\.0\.1:\d+) metrics=(127\.0\.0\.1:\d+)`).FindStringSubmatch(lines.Text())
		if m != nil {
			return m[1], m[2], cmd, lines
		}
	}
	t.Fatal("no startup line")
	return "", "", nil, nil
}

func get(ctx context.Context, t *testing.T, url string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Body.Close() }()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return r.StatusCode, string(body)
}

// Importing net/http/pprof registers every profile on http.DefaultServeMux. indexd serves
// its own mux, so only /metrics and, if asked for, the mutex profile are reachable.
func TestOnlyTheMutexProfileIsServed(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	for _, rate := range []string{"0", "1"} {
		_, metrics, _, _ := startIndexd(ctx, t, nil, "-mutex-profile-rate", rate)
		base := "http://" + metrics
		want := map[string]int{
			"/debug/pprof/":          http.StatusNotFound,
			"/debug/pprof/heap":      http.StatusNotFound,
			"/debug/pprof/goroutine": http.StatusNotFound,
			"/debug/pprof/cmdline":   http.StatusNotFound,
			"/debug/pprof/profile":   http.StatusNotFound,
			"/debug/pprof/mutex":     http.StatusNotFound,
			"/metrics":               http.StatusOK,
		}
		if rate == "1" {
			want["/debug/pprof/mutex"] = http.StatusOK
		}
		for path, code := range want {
			if got, _ := get(ctx, t, base+path); got != code {
				t.Errorf("-mutex-profile-rate %s: %s answered %d, want %d", rate, path, got, code)
			}
		}
	}
}

// The server describes itself on /metrics, so that a measurement records the server it
// ran against.
func TestServerInfoDescribesTheServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	_, metrics, _, _ := startIndexd(ctx, t, nil, "-resolution", "8", "-mutex-profile-rate", "3", "-shutdown-drain", "2s")
	_, body := get(ctx, t, "http://"+metrics+"/metrics")
	var info string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "geodispatch_server_info{") {
			info = line
		}
	}
	if !strings.HasSuffix(info, "} 1") {
		t.Fatalf("no geodispatch_server_info with value 1: %q", info)
	}
	for _, want := range []string{
		`resolution="8"`, `mutex_profile_rate="3"`, `shutdown_drain="2s"`,
		`faults="none (built without faultinject)"`, `cpus="`, `gomaxprocs="`, `git_commit="`, `go_version="go`,
	} {
		if !strings.Contains(info, want) {
			t.Errorf("server info lacks %s: %s", want, info)
		}
	}
}
