//go:build !faultinject

package main

import (
	"context"

	"google.golang.org/grpc"

	"github.com/suryatejb/geodispatch/internal/index"
)

// faultInterceptors is empty in a normal build; see fault_on.go.
func faultInterceptors(context.Context, *index.Index) []grpc.UnaryServerInterceptor { return nil }
