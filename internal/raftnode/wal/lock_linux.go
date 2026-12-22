package wal

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// Lock takes an exclusive, non-blocking flock(2) on the directory itself, so the log
// needs no lock file of its own. A flock belongs to the open file description, not to the
// process: another Open, in this process or another, opens the directory again, gets a
// description of its own and is refused with ErrInUse, until this one is closed or its
// process ends. This is not a classic POSIX fcntl lock (F_SETLK), which belongs to the
// process: a second Open in the same process would be granted it, and closing any
// descriptor of the directory would release it. Nor is it an open-file-description
// fcntl lock (F_OFD_SETLK), which would behave like flock here.
//
// The log needs a local file system. On NFS, Linux emulates flock with fcntl locks held
// on the server, and an exclusive fcntl lock needs a file open for writing, which a
// directory can't be: Lock should then fail with EBADF and Open refuse the log
// (anticipated, not yet encountered). Mounted with local_lock=flock, the lock would hold
// only on one machine. The log is not checked on NFS.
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
