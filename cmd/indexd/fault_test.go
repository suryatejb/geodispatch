//go:build faultinject && !windows

package main

import (
	"context"
	"strings"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"

	pb "github.com/suryatejb/geodispatch/api/geodispatch/v1"
)

// A call still running when SIGTERM comes is allowed to finish, and the server then stops
// cleanly. The pause fault holds the call: pauses of 3 s start 1 s after startup.
func TestFaultInjectionShutdownLetsCallsFinish(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	addr, metrics, cmd, lines := startIndexd(ctx, t, []string{"-tags", "faultinject"},
		"-fault-pause-every", "1s", "-fault-pause-for", "3s")
	if _, body := get(ctx, t, "http://"+metrics+"/metrics"); !strings.Contains(body, `faults="faultinject build; pause 3s every 1s; read-lock hold off"`) {
		t.Error("the server info doesn't describe the pause")
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	time.Sleep(1500 * time.Millisecond) // inside the first pause, which lasts until about 4 s
	type reply struct {
		err  error
		when time.Time
	}
	replied := make(chan reply, 1)
	go func() {
		_, err := pb.NewQueryServiceClient(conn).FindNearest(ctx, &pb.FindNearestRequest{Lat: proto.Float64(40.75), Lng: proto.Float64(-73.96), K: 1})
		replied <- reply{err, time.Now()}
	}()
	select {
	case r := <-replied:
		t.Fatalf("the call returned (%v) before the pause ended; the test can't check the shutdown", r.err)
	case <-time.After(500 * time.Millisecond):
	}
	signalled := time.Now()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	r := <-replied
	if r.err != nil {
		t.Errorf("the call in progress at SIGTERM failed: %v", r.err)
	}
	if r.when.Sub(signalled) < 500*time.Millisecond {
		t.Errorf("the call returned %v after SIGTERM; it should have waited for the pause", r.when.Sub(signalled))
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
