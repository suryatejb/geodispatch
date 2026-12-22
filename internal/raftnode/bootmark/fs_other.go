//go:build !linux

package bootmark

import (
	"errors"
	"io"
)

var errLinuxOnly = errors.New("bootmark: needs Linux, where the replicas run")

// Lock is not available: the replicas run on Linux.
func (OS) Lock(string) (io.Closer, error) { return nil, errLinuxOnly }

// IsTmpfs is not available: the replicas run on Linux.
func (OS) IsTmpfs(string) (bool, error) { return false, errLinuxOnly }
