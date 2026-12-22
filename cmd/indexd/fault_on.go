//go:build faultinject

// Fault injection, built only with "-tags faultinject": a normal build has none of it.
// It exists to prove that the load generator sees a stalled server.

package main

import (
	"context"
	"flag"
	"fmt"
	"sync"
	"time"

	"google.golang.org/grpc"

	"github.com/suryatejb/geodispatch/internal/index"
)

var (
	pauseEvery = flag.Duration("fault-pause-every", 0, "FAULT INJECTION: pause request handling this often (0 = never)")
	pauseFor   = flag.Duration("fault-pause-for", 200*time.Millisecond, "FAULT INJECTION: how long each pause lasts")
	pauseGate  sync.RWMutex

	holdEvery = flag.Duration("fault-read-hold-every", 0, "FAULT INJECTION: hold the index's read lock this often (0 = never)")
	holdFor   = flag.Duration("fault-read-hold-for", 50*time.Millisecond, "FAULT INJECTION: how long each hold lasts")
)

// faultInterceptors starts the faults asked for, and returns the pause interceptor if
// pauses are among them.
func faultInterceptors(ctx context.Context, ix *index.Index) []grpc.UnaryServerInterceptor {
	if *holdEvery > 0 {
		fmt.Printf("indexd: FAULT INJECTION ON: holding the index read lock %v every %v\n", *holdFor, *holdEvery)
		go every(ctx, *holdEvery, func() { ix.HoldReadLock(*holdFor, nil) })
	}
	if *pauseEvery <= 0 {
		return nil
	}
	fmt.Printf("indexd: FAULT INJECTION ON: pausing %v every %v\n", *pauseFor, *pauseEvery)
	go every(ctx, *pauseEvery, func() {
		pauseGate.Lock()
		time.Sleep(*pauseFor)
		pauseGate.Unlock()
	})
	return []grpc.UnaryServerInterceptor{pauseRequests}
}

// faults describes the fault injection of this build and run, for geodispatch_server_info.
func faults() string {
	pause, hold := "off", "off"
	if *pauseEvery > 0 {
		pause = fmt.Sprintf("%v every %v", *pauseFor, *pauseEvery)
	}
	if *holdEvery > 0 {
		hold = fmt.Sprintf("%v every %v", *holdFor, *holdEvery)
	}
	return fmt.Sprintf("faultinject build; pause %s; read-lock hold %s", pause, hold)
}

// every runs f at each interval until ctx ends.
func every(ctx context.Context, interval time.Duration, f func()) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			f()
		}
	}
}

// pauseRequests holds every call while a pause is on.
func pauseRequests(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	pauseGate.RLock()
	pauseGate.RUnlock() //nolint:staticcheck // SA2001: waiting for the gate is the point
	return handler(ctx, req)
}
