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
)

var (
	pauseEvery = flag.Duration("fault-pause-every", 0, "FAULT INJECTION: pause request handling this often (0 = never)")
	pauseFor   = flag.Duration("fault-pause-for", 200*time.Millisecond, "FAULT INJECTION: how long each pause lasts")
	pauseGate  sync.RWMutex
)

// faultInterceptors returns the pause interceptor and starts the pauses, if asked for.
func faultInterceptors(ctx context.Context) []grpc.UnaryServerInterceptor {
	if *pauseEvery <= 0 {
		return nil
	}
	fmt.Printf("indexd: FAULT INJECTION ON: pausing %v every %v\n", *pauseFor, *pauseEvery)
	go func() {
		tick := time.NewTicker(*pauseEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				pauseGate.Lock()
				time.Sleep(*pauseFor)
				pauseGate.Unlock()
			}
		}
	}()
	return []grpc.UnaryServerInterceptor{pauseRequests}
}

// pauseRequests holds every call while a pause is on.
func pauseRequests(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	pauseGate.RLock()
	pauseGate.RUnlock() //nolint:staticcheck // SA2001: waiting for the gate is the point
	return handler(ctx, req)
}
