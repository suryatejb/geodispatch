//go:build !faultinject

package main

import (
	"context"

	"google.golang.org/grpc"
)

// faultInterceptors is empty in a normal build; see fault_on.go.
func faultInterceptors(context.Context) []grpc.UnaryServerInterceptor { return nil }
