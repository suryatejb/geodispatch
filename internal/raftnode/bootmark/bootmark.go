// Package bootmark keeps a replica's write-ahead log closed, after the log returned
// wal.ErrUnsafe, until the machine restarts.
//
// After a write or sync of the log fails, the kernel may still hold, in its page cache,
// data that never reached the disk; a process that reopens the log in the same boot
// could read it and take it as durable. A restart of the process or of its container
// does not empty the page cache; a restart of the machine does. So the replica writes a
// marker holding the kernel's boot ID, and exits non-zero; at start, before it opens the
// log, it refuses to go on while a marker holds the current boot ID.
//
// The marker is written to two places: first a directory on a tmpfs, which outlives the
// container but not the machine, then the replica's state directory on disk, outside
// the log's directory. The tmpfs copy needs no sync and holds even when the disk is
// failing; it is written first, so a process killed while writing the disk copy has
// already left one. The disk copy is synced (the file, then its directory, after a
// rename into place): a disk whose writeback failed may drop clean pages from the page
// cache, so an unsynced marker could vanish within the same boot. The disk copy is what
// still refuses the start if the tmpfs directory was not, after all, a tmpfs, or was
// lost with the container.
//
// The check holds an exclusive lock on the state directory for as long as the process
// runs (Check returns it), so that no second process can read or remove a marker while
// a replica that may still write one is alive.
//
// A marker from an earlier boot is removed at start, once every marker has been read.
package bootmark

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Name is the marker's file name, in each of its directories.
const Name = "wal-unsafe"

// lockName is the file in the state directory that Check locks.
const lockName = "wal-unsafe.lock"

// tmpName is the disk marker before its rename into place.
const tmpName = Name + ".tmp"

// BootIDFile is where Linux gives the kernel's boot ID, a random UUID made at each boot.
const BootIDFile = "/proc/sys/kernel/random/boot_id"

// ErrSameBoot means a marker holds the current boot ID: the log failed in this boot,
// and must not be opened before the machine restarts.
var ErrSameBoot = errors.New("bootmark: the log failed in this boot; restart the machine before opening it")

// ErrUnreadable means a marker exists but can't be read, is not a regular file, or makes
// no sense. The replica refuses to start: the marker may be from this boot. An operator
// who has checked that the machine restarted since the log failed removes the file
// named in the error.
var ErrUnreadable = errors.New("bootmark: a marker can't be read; remove it only once the machine has restarted")

// ErrNotTmpfs means the directory given as the tmpfs is not on a tmpfs (or ramfs), so a
// marker there would not be emptied by a restart of the machine, or would not outlive
// the container. The replica refuses to start: it is a deployment mistake.
var ErrNotTmpfs = errors.New("bootmark: the tmpfs directory is not on a tmpfs")

// ErrInUse means another process holds the state directory's lock.
var ErrInUse = errors.New("bootmark: the state directory is in use by another process")

// ErrNotWritten means no marker could be written anywhere: nothing stops a restart in
// this boot from opening the log.
var ErrNotWritten = errors.New("bootmark: no marker could be written; do not restart this replica before the machine restarts")

var bootIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

const header = "geodispatch wal-unsafe v1\n"

// FS is the file system the marker is written to: the real one (OS), or, in tests, one
// whose calls can be made to fail.
type FS interface {
	MkdirAll(dir string) error
	// WriteFile creates the file, or empties an existing one, and writes data to it;
	// with sync set it then syncs the file, through the same open file.
	WriteFile(name string, data []byte, sync bool) error
	Rename(oldName, newName string) error
	SyncDir(dir string) error
	// Lstat describes the name itself, not what a symbolic link points to.
	Lstat(name string) (fs.FileInfo, error)
	ReadFile(name string) ([]byte, error)
	Remove(name string) error
	// Lock takes an exclusive lock on the file name, created if missing, without
	// waiting; it fails with ErrInUse if the lock is held. Closing what it returns
	// releases the lock, and so does the end of the process.
	Lock(name string) (io.Closer, error)
	// IsTmpfs reports whether dir is on a tmpfs or ramfs.
	IsTmpfs(dir string) (bool, error)
}

// OS is the real file system.
type OS struct{}

// MkdirAll creates dir and its parents.
func (OS) MkdirAll(dir string) error { return os.MkdirAll(dir, 0o750) }

// WriteFile writes data to name, creating or emptying it first, and syncs it if asked.
func (OS) WriteFile(name string, data []byte, sync bool) error {
	f, err := os.OpenFile(filepath.Clean(name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil && sync {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// Rename renames a file.
func (OS) Rename(oldName, newName string) error { return os.Rename(oldName, newName) }

// SyncDir makes the entries of dir durable.
func (OS) SyncDir(dir string) error {
	d, err := os.Open(filepath.Clean(dir))
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// Lstat describes the name itself.
func (OS) Lstat(name string) (fs.FileInfo, error) { return os.Lstat(name) }

// ReadFile reads the whole file.
func (OS) ReadFile(name string) ([]byte, error) { return os.ReadFile(filepath.Clean(name)) }

// Remove removes the file.
func (OS) Remove(name string) error { return os.Remove(name) }

// Marker is where a replica keeps its marker.
type Marker struct {
	FS FS
	// StateDir is the replica's state directory, on disk, outside the log's directory.
	StateDir string
	// TmpfsDir is a directory on a tmpfs that outlives the container but not the
	// machine (in Kubernetes, a directory of the host's /run mounted into the pod).
	TmpfsDir string
}

// BootID reads the kernel's boot ID.
func BootID() (string, error) {
	b, err := os.ReadFile(BootIDFile)
	if err != nil {
		return "", fmt.Errorf("bootmark: reading the boot ID: %w", err)
	}
	id := strings.TrimSpace(string(b))
	if !bootIDPattern.MatchString(id) {
		return "", fmt.Errorf("bootmark: the boot ID %q is not a UUID", id)
	}
	return id, nil
}

func (m Marker) valid(bootID string) error {
	if !bootIDPattern.MatchString(bootID) {
		return fmt.Errorf("bootmark: the boot ID %q is not a UUID", bootID)
	}
	if m.StateDir == "" || m.TmpfsDir == "" || filepath.Clean(m.StateDir) == filepath.Clean(m.TmpfsDir) {
		return errors.New("bootmark: a state directory and a separate tmpfs directory are both needed")
	}
	return nil
}

// tmpfs makes the tmpfs directory if needed, and checks that it is on a tmpfs.
func (m Marker) tmpfs() error {
	if err := m.FS.MkdirAll(m.TmpfsDir); err != nil {
		return err
	}
	ok, err := m.FS.IsTmpfs(m.TmpfsDir)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotTmpfs, m.TmpfsDir)
	}
	return nil
}

func content(bootID string) []byte { return []byte(header + "boot_id " + bootID + "\n") }

// Write writes a marker holding bootID to the tmpfs, then, synced, to the state
// directory. It returns nil if both copies were written. If only one was, it returns
// the other's error; if neither was, it returns ErrNotWritten with both errors.
func (m Marker) Write(bootID string) error {
	if err := m.valid(bootID); err != nil {
		return err
	}
	tmpfsErr := m.tmpfs()
	if tmpfsErr == nil {
		tmpfsErr = m.FS.WriteFile(filepath.Join(m.TmpfsDir, Name), content(bootID), false)
	}
	diskErr := m.writeDisk(bootID)
	switch {
	case tmpfsErr == nil && diskErr == nil:
		return nil
	case tmpfsErr != nil && diskErr != nil:
		return fmt.Errorf("%w: on the tmpfs, %s: %w; on disk, %s: %w", ErrNotWritten, m.TmpfsDir, tmpfsErr, m.StateDir, diskErr)
	case tmpfsErr != nil:
		return fmt.Errorf("bootmark: the marker is on disk only; on the tmpfs, %s: %w", m.TmpfsDir, tmpfsErr)
	default:
		return fmt.Errorf("bootmark: the marker is on the tmpfs only; on disk, %s: %w", m.StateDir, diskErr)
	}
}

// writeDisk writes the disk copy: a temporary file, synced, renamed into place, and the
// directory synced. A failed attempt removes what it left, if it can.
func (m Marker) writeDisk(bootID string) error {
	if err := m.FS.MkdirAll(m.StateDir); err != nil {
		return err
	}
	tmp := filepath.Join(m.StateDir, tmpName)
	err := m.FS.WriteFile(tmp, content(bootID), true)
	if err == nil {
		err = m.FS.Rename(tmp, filepath.Join(m.StateDir, Name))
	}
	if err == nil {
		return m.FS.SyncDir(m.StateDir)
	}
	if rerr := m.FS.Remove(tmp); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
		err = errors.Join(err, rerr)
	}
	return err
}

// Exit is what a replica does when the log returns ErrUnsafe: it writes the marker,
// says on w what happened and what to do, and returns the status to exit with, which is
// never 0. cause is the log's error.
func (m Marker) Exit(bootID string, cause error, w io.Writer) int {
	err := m.Write(bootID)
	switch {
	case err == nil:
		_, _ = fmt.Fprintf(w, "the write-ahead log failed (%v); a marker in %s and %s keeps it closed until the machine restarts\n", cause, m.StateDir, m.TmpfsDir)
	case errors.Is(err, ErrNotWritten):
		_, _ = fmt.Fprintf(w, "WARNING: the write-ahead log failed (%v), and %v. Nothing stops a restart in this boot from reading data the disk does not hold.\n", cause, err)
	default:
		_, _ = fmt.Fprintf(w, "the write-ahead log failed (%v); %v; that copy keeps the log closed until the machine restarts\n", cause, err)
	}
	return 2
}

// Check runs at start, before the log is opened. It takes the state directory's lock,
// which the replica keeps until it exits (Check returns it), then looks for a marker on
// the tmpfs and on disk. It refuses the start with ErrSameBoot if one holds bootID, and
// with ErrUnreadable if one can't be read, is not a regular file, or makes no sense;
// only then does it remove the markers of earlier boots, and what an interrupted disk
// write left.
func (m Marker) Check(bootID string) (io.Closer, error) {
	if err := m.valid(bootID); err != nil {
		return nil, err
	}
	if err := m.FS.MkdirAll(m.StateDir); err != nil {
		return nil, fmt.Errorf("bootmark: the state directory: %w", err)
	}
	lock, err := m.FS.Lock(filepath.Join(m.StateDir, lockName))
	if err != nil {
		return nil, err
	}
	if err := m.check(bootID); err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	return lock, nil
}

func (m Marker) check(bootID string) error {
	if err := m.tmpfs(); err != nil {
		return err
	}
	var stale []string
	for _, name := range []string{
		filepath.Join(m.TmpfsDir, Name),
		filepath.Join(m.StateDir, Name),
		filepath.Join(m.StateDir, tmpName),
	} {
		fi, err := m.FS.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%w: %s: %w", ErrUnreadable, name, err)
		}
		b, err := []byte(nil), error(nil)
		if fi.Mode().IsRegular() {
			b, err = m.FS.ReadFile(name)
		} else {
			err = fmt.Errorf("not a regular file (%v)", fi.Mode().Type())
		}
		if err != nil {
			return fmt.Errorf("%w: %s: %w", ErrUnreadable, name, err)
		}
		id, ok := parse(b)
		switch {
		case ok && id == bootID:
			return fmt.Errorf("%w: %s, boot %s", ErrSameBoot, name, id)
		case !ok && filepath.Base(name) == tmpName:
			// A disk write cut short. The tmpfs copy, written first, decides whether
			// it was in this boot; if that copy is gone, the machine has restarted.
		case !ok:
			return fmt.Errorf("%w: %s holds %q", ErrUnreadable, name, clip(b))
		}
		stale = append(stale, name)
	}
	for _, name := range stale {
		if err := m.FS.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("bootmark: removing a marker from an earlier boot, %s: %w", name, err)
		}
	}
	if len(stale) > 0 {
		if err := m.FS.SyncDir(m.StateDir); err != nil {
			return fmt.Errorf("bootmark: removing markers from an earlier boot: %w", err)
		}
	}
	return nil
}

// clip keeps an error short when a stray file is large.
func clip(b []byte) []byte {
	if len(b) > 128 {
		return b[:128]
	}
	return b
}

// parse returns the boot ID a marker holds, if the marker is whole and well formed.
func parse(b []byte) (string, bool) {
	rest, ok := strings.CutPrefix(string(b), header+"boot_id ")
	if !ok {
		return "", false
	}
	id, ok := strings.CutSuffix(rest, "\n")
	if !ok || !bootIDPattern.MatchString(id) {
		return "", false
	}
	return id, true
}
