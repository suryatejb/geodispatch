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
// runs (Check returns it), so that no second process can read or remove this replica's
// markers while a replica that may still write one is alive. Replicas on one machine
// may share the tmpfs directory: each has its own marker there, named with its ID.
// The temporary disk file is named with the boot ID, so one cut short still refuses
// a start in its boot.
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
	"sync"
)

// Name is the marker's file name, in each of its directories.
const Name = "wal-unsafe"

// lockName is the file in the state directory that Check locks.
const lockName = "wal-unsafe.lock"

// tmpName is the disk marker before its rename into place. It holds the boot ID, so a
// temporary file cut short still says which boot wrote it.
func tmpName(bootID string) string { return Name + "." + bootID + ".tmp" }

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

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

var bootIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

const header = "geodispatch wal-unsafe v1\n"

// FS is the file system the marker is written to: the real one (OS), or, in tests, one
// whose calls can be made to fail.
type FS interface {
	MkdirAll(dir string) error
	// WriteFile creates the file, or empties an existing one, and writes data to it;
	// with sync set it then syncs the file, through the same open file. It does not
	// follow a symbolic link at name.
	WriteFile(name string, data []byte, sync bool) error
	// ReadDir returns the names in dir.
	ReadDir(dir string) ([]string, error)
	Rename(oldName, newName string) error
	SyncDir(dir string) error
	// Lstat describes the name itself, not what a symbolic link points to.
	Lstat(name string) (fs.FileInfo, error)
	ReadFile(name string) ([]byte, error)
	Remove(name string) error
	// Lock takes an exclusive lock on the file name, created if missing, without
	// waiting; it fails with ErrInUse if the lock is held, and refuses a symbolic link
	// at name. Closing what it returns releases the lock, and so does the end of the
	// process.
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
	f, err := os.OpenFile(filepath.Clean(name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC|noFollow, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil && sync {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// ReadDir returns the names in dir.
func (OS) ReadDir(dir string) ([]string, error) {
	des, err := os.ReadDir(dir)
	names := make([]string, len(des))
	for i, de := range des {
		names[i] = de.Name()
	}
	return names, err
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
	// ID names the replica (lowercase letters, digits and dashes), so that replicas on
	// one machine that share the tmpfs directory each have their own marker there. It
	// must be unique among them: with several shards, it names the shard too.
	ID string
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
	if !idPattern.MatchString(m.ID) {
		return fmt.Errorf("bootmark: the replica ID %q is not lowercase letters, digits and dashes", m.ID)
	}
	if !filepath.IsAbs(m.StateDir) || !filepath.IsAbs(m.TmpfsDir) || within(m.StateDir, m.TmpfsDir) || within(m.TmpfsDir, m.StateDir) {
		return errors.New("bootmark: a state directory and a tmpfs directory are both needed, as absolute paths, neither inside the other")
	}
	return nil
}

// within reports whether dir is base or inside it, by their cleaned paths.
func within(dir, base string) bool {
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(dir))
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))))
}

func (m Marker) tmpfsName() string { return filepath.Join(m.TmpfsDir, Name+"."+m.ID) }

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

// writeMu keeps two Writes in one process (two calls that both got ErrUnsafe) from
// writing the same files at once.
var writeMu sync.Mutex

// Write writes a marker holding bootID to the tmpfs, then, synced, to the state
// directory. It returns nil if both copies were written. If only one was, it returns
// the other's error; if neither was, it returns ErrNotWritten with both errors. bootID
// is read once, at start, so that a failure then does not stop the marker.
func (m Marker) Write(bootID string) error {
	if err := m.valid(bootID); err != nil {
		return fmt.Errorf("%w: %w", ErrNotWritten, err)
	}
	writeMu.Lock()
	defer writeMu.Unlock()
	tmpfsErr := m.tmpfs()
	if tmpfsErr == nil {
		tmpfsErr = m.FS.WriteFile(m.tmpfsName(), content(bootID), false)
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
// directory synced. A failed attempt keeps what it left: Check refuses the start while a
// temporary file of this boot is there, whatever it holds, and removes it after a
// restart of the machine.
func (m Marker) writeDisk(bootID string) error {
	if err := m.FS.MkdirAll(m.StateDir); err != nil {
		return err
	}
	tmp := filepath.Join(m.StateDir, tmpName(bootID))
	if err := m.FS.WriteFile(tmp, content(bootID), true); err != nil {
		return err
	}
	if err := m.FS.Rename(tmp, filepath.Join(m.StateDir, Name)); err != nil {
		return err
	}
	return m.FS.SyncDir(m.StateDir)
}

// Exit is what a replica does when the log returns ErrUnsafe: it writes the marker,
// says on w what happened and what to do, and returns the status to exit with,
// ExitStatus. cause is the log's error. A disk that stalls may hold Exit in its sync; the
// tmpfs copy is written before that.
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
	return ExitStatus
}

// ExitStatus is the status a replica exits with after Exit: 3, which neither the flag
// package (2 for a bad flag) nor Go's runtime (2 after a panic) uses, so that the
// status alone says the marker was written, or tried.
const ExitStatus = 3

// Check runs at start, before the log is opened. It takes the state directory's lock,
// which the replica keeps until it exits: Check returns it, and the caller must keep it
// reachable (closing it at exit), since an unreachable file may be closed by the
// garbage collector, which would release the lock. It then looks for a marker on the
// tmpfs and on disk. It refuses the start with ErrSameBoot if one holds bootID, and
// with ErrUnreadable if one can't be read, is not a regular file, or makes no sense;
// only then does it remove the markers of earlier boots, and what an interrupted disk
// write left. A symbolic link at the lock file refuses every start, after a restart
// too, until an operator removes it.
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
	names, err := m.FS.ReadDir(m.StateDir)
	if err != nil {
		return fmt.Errorf("%w: the state directory: %w", ErrUnreadable, err)
	}
	// Temporary disk files, each named with its boot. One that can't be removed (a
	// directory with files in it, say) refuses every start until an operator removes it.
	for _, n := range names {
		id, ok := strings.CutSuffix(strings.TrimPrefix(n, Name+"."), ".tmp")
		if !ok || !strings.HasPrefix(n, Name+".") {
			continue
		}
		if id == bootID {
			return fmt.Errorf("%w: %s, a temporary marker of this boot", ErrSameBoot, filepath.Join(m.StateDir, n))
		}
		stale = append(stale, filepath.Join(m.StateDir, n))
	}
	for _, name := range []string{m.tmpfsName(), filepath.Join(m.StateDir, Name)} {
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
