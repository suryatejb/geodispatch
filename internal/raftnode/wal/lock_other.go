//go:build !linux

package wal

import (
	"errors"
	"io"
)

// Lock is not supported here: the log runs on Linux, where it syncs directories and
// locks them.
func (OS) Lock(string) (io.Closer, error) {
	return nil, errors.New("wal: the log runs only on Linux")
}
