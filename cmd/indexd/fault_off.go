//go:build !faultinject

package main

import (
	"context"

	"google.golang.org/grpc"

	"github.com/suryatejb/geodispatch/internal/index"
)

// faultInterceptors is empty in a normal build; see fault_on.go.
func faultInterceptors(context.Context, *index.Index) []grpc.UnaryServerInterceptor { return nil }

// faults describes the fault injection of this build, for geodispatch_server_info.
func faults() string { return "none (built without faultinject)" }
