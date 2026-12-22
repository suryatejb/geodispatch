package wal

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// FS is the file system the log writes to: the real one (OS), or, in tests, one that
// loses what was not synced when it crashes. Names are paths; a directory's entries
// (files created, renamed or removed in it) are durable only once SyncDir has run on it.
type FS interface {
	MkdirAll(dir string) error
	// ReadDir returns the names of the files in dir, sorted.
	ReadDir(dir string) ([]string, error)
	ReadFile(name string) ([]byte, error)
	// Create makes a new, empty file; it fails if the file exists.
	Create(name string) (File, error)
	// OpenAppend opens an existing file for writing at its end.
	OpenAppend(name string) (File, error)
	Truncate(name string, size int64) error
	Rename(oldName, newName string) error
	Remove(name string) error
	SyncDir(dir string) error
	// Lock takes an exclusive lock on the directory dir, without waiting: it fails
	// with ErrInUse if the lock is held, by this process or another. Closing what it
	// returns releases the lock, and so does the end of the process.
	Lock(dir string) (io.Closer, error)
}

// File is a file open for appending.
type File interface {
	Write(p []byte) (int, error)
	// Sync makes everything written so far durable.
	Sync() error
	Close() error
}

// OS is the real file system.
type OS struct{}

// MkdirAll creates dir and its parents.
func (OS) MkdirAll(dir string) error { return os.MkdirAll(dir, 0o750) }

// ReadDir lists every name in dir, sorted, directories and links included, so that Open
// refuses what it does not know instead of passing over it.
func (OS) ReadDir(dir string) ([]string, error) {
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(des))
	for _, de := range des {
		names = append(names, de.Name())
	}
	slices.Sort(names)
	return names, nil
}

// ReadFile reads a whole file.
func (OS) ReadFile(name string) ([]byte, error) { return os.ReadFile(filepath.Clean(name)) }

// Create makes a new file, failing if it exists.
func (OS) Create(name string) (File, error) {
	return os.OpenFile(filepath.Clean(name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

// OpenAppend opens an existing file for appending.
func (OS) OpenAppend(name string) (File, error) {
	return os.OpenFile(filepath.Clean(name), os.O_WRONLY|os.O_APPEND, 0)
}

// Truncate cuts a file to size and syncs it, so the cut survives a crash.
func (OS) Truncate(name string, size int64) error {
	f, err := os.OpenFile(filepath.Clean(name), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if err := f.Truncate(size); err != nil {
		return errors.Join(err, f.Close())
	}
	return errors.Join(f.Sync(), f.Close())
}

// Rename renames a file.
func (OS) Rename(oldName, newName string) error { return os.Rename(oldName, newName) }

// Remove removes a file; a file that is already gone is not an error.
func (OS) Remove(name string) error {
	if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// SyncDir makes dir's entries durable.
func (OS) SyncDir(dir string) error {
	d, err := os.Open(filepath.Clean(dir))
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
