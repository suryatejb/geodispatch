// Package bootmark keeps a replica's write-ahead log closed, after the log returned
// wal.ErrUnsafe, until the machine restarts.
//
// After a write or sync of the log fails, the kernel may still hold, in its page cache,
// data that never reached the disk; a process that reopens the log in the same boot
// could read it and take it as durable. A restart of the process or of its container
// does not empty the page cache; a restart of the machine does. So the replica writes a
// marker holding the kernel's boot ID, and exits; at start, before it opens the log, it
// refuses to go on while a marker holds the current boot ID.
//
// The marker is written to the replica's state directory, outside the log's directory,
// and, if that write fails, to a directory on a tmpfs that outlives the container but
// not the machine. A marker from an earlier boot is removed at start.
//
// The marker is not synced. It only has to be read again in the same boot, where the
// page cache holds it whether it was synced or not; a power cut starts a new boot, and
// the marker is then removed anyway. Not syncing also lets the write succeed on a disk
// whose syncs fail, which is the disk the log just failed on.
package bootmark

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Name is the marker's file name, in each of its directories.
const Name = "wal-unsafe"

// BootIDFile is where Linux gives the kernel's boot ID, a random UUID made at each boot.
const BootIDFile = "/proc/sys/kernel/random/boot_id"

// ErrSameBoot means a marker holds the current boot ID: the log failed in this boot,
// and must not be opened before the machine restarts.
var ErrSameBoot = errors.New("bootmark: the log failed in this boot; restart the machine before opening it")

// ErrUnreadable means a marker exists but can't be read or makes no sense. The replica
// refuses to start: the marker may be from this boot. An operator who has checked that
// the machine restarted since the log failed removes the file named in the error.
var ErrUnreadable = errors.New("bootmark: a marker can't be read; remove it only once the machine has restarted")

var bootIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

const header = "geodispatch wal-unsafe v1\n"

// FS is the file system the marker is written to: the real one (OS), or, in tests, one
// whose calls can be made to fail.
type FS interface {
	MkdirAll(dir string) error
	// WriteFile creates the file, or empties an existing one, and writes data to it.
	WriteFile(name string, data []byte) error
	ReadFile(name string) ([]byte, error)
	Remove(name string) error
}

// OS is the real file system.
type OS struct{}

// MkdirAll creates dir and its parents.
func (OS) MkdirAll(dir string) error { return os.MkdirAll(dir, 0o750) }

// WriteFile writes data to name, creating or emptying it first.
func (OS) WriteFile(name string, data []byte) error { return os.WriteFile(name, data, 0o600) }

// ReadFile reads the whole file.
func (OS) ReadFile(name string) ([]byte, error) { return os.ReadFile(filepath.Clean(name)) }

// Remove removes the file.
func (OS) Remove(name string) error { return os.Remove(name) }

// Marker is where a replica keeps its marker.
type Marker struct {
	FS FS
	// Dirs are the marker's directories, in the order Write tries them: the state
	// directory on disk first, then the directory on a tmpfs. Check looks in all.
	Dirs []string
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

// Write writes a marker holding bootID, to the first of m.Dirs where the write works,
// and returns that directory. If every write fails, it returns all their errors: the
// replica must then say loudly that nothing stops a restart in this boot from opening
// the log, and exit non-zero all the same.
func (m Marker) Write(bootID string) (string, error) {
	if !bootIDPattern.MatchString(bootID) {
		return "", fmt.Errorf("bootmark: the boot ID %q is not a UUID", bootID)
	}
	if len(m.Dirs) == 0 {
		return "", errors.New("bootmark: no directory for the marker")
	}
	var errs []error
	for _, dir := range m.Dirs {
		err := m.FS.MkdirAll(dir)
		if err == nil {
			err = m.FS.WriteFile(filepath.Join(dir, Name), []byte(header+"boot_id "+bootID+"\n"))
		}
		if err == nil {
			return dir, nil
		}
		errs = append(errs, fmt.Errorf("bootmark: writing the marker in %s: %w", dir, err))
	}
	return "", errors.Join(errs...)
}

// Check looks for a marker in each of m.Dirs. It returns ErrSameBoot if one holds
// bootID, and ErrUnreadable if one can't be read or makes no sense; it removes a marker
// from an earlier boot. It returns nil when the log may be opened.
func (m Marker) Check(bootID string) error {
	if !bootIDPattern.MatchString(bootID) {
		return fmt.Errorf("bootmark: the boot ID %q is not a UUID", bootID)
	}
	if len(m.Dirs) == 0 {
		return errors.New("bootmark: no directory for the marker")
	}
	// Read every marker before removing any, so that a marker of this boot in one
	// place refuses the start even when another place holds an earlier one.
	var earlier []string
	for _, dir := range m.Dirs {
		name := filepath.Join(dir, Name)
		b, err := m.FS.ReadFile(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%w: %s: %w", ErrUnreadable, name, err)
		}
		id, ok := parse(b)
		if !ok {
			return fmt.Errorf("%w: %s holds %q", ErrUnreadable, name, b)
		}
		if id == bootID {
			return fmt.Errorf("%w: %s, boot %s", ErrSameBoot, name, id)
		}
		earlier = append(earlier, name)
	}
	for _, name := range earlier {
		if err := m.FS.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("bootmark: removing a marker from an earlier boot, %s: %w", name, err)
		}
	}
	return nil
}

// parse returns the boot ID a marker holds, if the marker is whole and well formed.
func parse(b []byte) (string, bool) {
	rest, ok := bytes.CutPrefix(b, []byte(header+"boot_id "))
	if !ok {
		return "", false
	}
	id, ok := bytes.CutSuffix(rest, []byte("\n"))
	if !ok || !bootIDPattern.Match(id) {
		return "", false
	}
	return string(id), true
}
