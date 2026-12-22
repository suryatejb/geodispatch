package bootmark

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// noFollow makes WriteFile and Lock refuse a symbolic link at the name.
const noFollow = syscall.O_NOFOLLOW

const (
	tmpfsMagic = 0x01021994
	ramfsMagic = 0x858458f6
)

// Lock takes an flock(2) lock on name, which belongs to the open file, so a second Lock
// in the same process fails as well.
func (OS) Lock(name string) (io.Closer, error) {
	f, err := os.OpenFile(filepath.Clean(name), os.O_RDWR|os.O_CREATE|noFollow, 0o600)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("bootmark: the lock file is a symbolic link, which is refused: remove it: %w", err)
	}
	if err != nil {
		return nil, fmt.Errorf("bootmark: the lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		cerr := f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.Join(fmt.Errorf("%w: %s", ErrInUse, name), cerr)
		}
		return nil, errors.Join(fmt.Errorf("bootmark: locking %s: %w", name, err), cerr)
	}
	return f, nil
}

// IsTmpfs reports whether dir is on a tmpfs or ramfs.
func (OS) IsTmpfs(dir string) (bool, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return false, err
	}
	return st.Type == tmpfsMagic || st.Type == ramfsMagic, nil
}
