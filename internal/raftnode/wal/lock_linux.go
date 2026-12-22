package wal

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// Lock takes an exclusive flock on the directory itself, so the log needs no lock file
// of its own. The lock belongs to the open directory: another Open, in this process or
// another, gets ErrInUse until it is closed or the process ends.
func (OS) Lock(dir string) (io.Closer, error) {
	d, err := os.Open(filepath.Clean(dir))
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = fmt.Errorf("%w: %s", ErrInUse, dir)
		}
		return nil, errors.Join(err, d.Close())
	}
	return d, nil
}
