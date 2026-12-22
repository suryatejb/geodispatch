package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// notAVolumeRoot refuses a log directory that is the root of a file system: there,
// mkfs leaves lost+found, which the log refuses as a file it does not know. The log
// belongs in a directory inside the volume. A directory that does not exist yet is
// checked through its parent.
func notAVolumeRoot(dir string) error {
	dir = filepath.Clean(dir)
	var st, parent syscall.Stat_t
	if err := syscall.Stat(dir, &st); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil // made inside its parent, so not a root
		}
		return err
	}
	if err := syscall.Stat(filepath.Dir(dir), &parent); err != nil {
		return err
	}
	if st.Dev != parent.Dev || st.Ino == parent.Ino {
		return fmt.Errorf("the log directory %s is the root of a file system; put it in a directory inside it", dir)
	}
	return nil
}
