//go:build linux

package bootmark

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const (
	thisBoot    = "0b5c2f9e-6a1d-4c3e-9f7a-2d8e4b6c1a3f"
	earlierBoot = "7e1a9c3b-2f4d-4b6e-8a0c-5d3f1e9b7c2a"
	laterBoot   = "c4d2e8f1-9a3b-4c5d-8e7f-1a2b3c4d5e6f"
)

// failFS is the real file system with some calls made to fail. fails holds pairs of a
// call ("MkdirAll", "WriteFile", "Sync" (of a file), "Rename", "SyncDir", "ReadFile", "Remove") and
// the directory, or the name, it fails in. A failed WriteFile still creates or empties
// the file and writes half of the data, as a real failed write may.
type failFS struct {
	OS
	fails    map[[2]string]bool
	notTmpfs bool // IsTmpfs answers false
}

var errInjected = errors.New("failFS: input/output error")

func (f failFS) fail(op, name string) bool {
	return f.fails[[2]string{op, name}] || f.fails[[2]string{op, filepath.Dir(name)}]
}

func (f failFS) MkdirAll(dir string) error {
	if f.fail("MkdirAll", dir) {
		return errInjected
	}
	return f.OS.MkdirAll(dir)
}

func (f failFS) WriteFile(name string, data []byte, sync bool) error {
	if f.fail("WriteFile", name) {
		if err := f.OS.WriteFile(name, data[:len(data)/2], false); err != nil {
			return err
		}
		return errInjected
	}
	if sync && f.fail("Sync", name) { // written, but the sync fails
		if err := f.OS.WriteFile(name, data, false); err != nil {
			return err
		}
		return errInjected
	}
	return f.OS.WriteFile(name, data, sync)
}

func (f failFS) Rename(oldName, newName string) error {
	if f.fail("Rename", newName) {
		return errInjected
	}
	return f.OS.Rename(oldName, newName)
}

func (f failFS) SyncDir(dir string) error {
	if f.fail("SyncDir", dir) {
		return errInjected
	}
	return f.OS.SyncDir(dir)
}

func (f failFS) ReadFile(name string) ([]byte, error) {
	if f.fail("ReadFile", name) {
		return nil, errInjected
	}
	return f.OS.ReadFile(name)
}

func (f failFS) Remove(name string) error {
	if f.fail("Remove", name) {
		return errInjected
	}
	return f.OS.Remove(name)
}

func (f failFS) IsTmpfs(dir string) (bool, error) {
	if f.notTmpfs {
		return false, nil
	}
	return f.OS.IsTmpfs(dir)
}

// places returns a marker on the real disk: a state directory, and a directory on the
// machine's tmpfs (/dev/shm), neither made yet, as on a replica's first start.
func places(t *testing.T) Marker {
	t.Helper()
	shm, err := os.MkdirTemp("/dev/shm", "bootmark-test-")
	if err != nil {
		t.Fatalf("a directory on /dev/shm, the tmpfs these tests need: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shm) })
	return Marker{FS: OS{}, ID: "r1", StateDir: filepath.Join(t.TempDir(), "state"), TmpfsDir: filepath.Join(shm, "geodispatch")}
}

func (m Marker) with(f FS) Marker { m.FS = f; return m }

func exists(t *testing.T, name string) bool {
	t.Helper()
	_, err := os.Lstat(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// start runs Check and, if it lets the replica start, releases the lock at once.
func start(m Marker, bootID string) error {
	lock, err := m.Check(bootID)
	if err == nil {
		err = lock.Close()
	}
	return err
}

// reboot empties the tmpfs, as a restart of the machine does.
func reboot(t *testing.T, m Marker) {
	t.Helper()
	if err := os.RemoveAll(m.TmpfsDir); err != nil {
		t.Fatal(err)
	}
}

func TestMarkerRefusesTheSameBoot(t *testing.T) {
	m := places(t)
	if err := start(m, thisBoot); err != nil {
		t.Fatalf("Check with no marker: %v", err)
	}
	if err := m.Write(thisBoot); err != nil {
		t.Fatalf("Write: %v", err)
	}
	for _, name := range []string{m.tmpfsName(), filepath.Join(m.StateDir, Name)} {
		if !exists(t, name) {
			t.Fatalf("no marker at %s", name)
		}
	}
	if exists(t, filepath.Join(m.StateDir, tmpName(thisBoot))) {
		t.Fatal("the temporary disk marker was left")
	}
	for i := range 2 { // and again: Check must not remove a marker of this boot
		if err := start(m, thisBoot); !errors.Is(err, ErrSameBoot) {
			t.Fatalf("Check %d in the same boot: %v, want ErrSameBoot", i, err)
		}
	}
	// The container's tmpfs copy lost, as with a wrong mount: the disk copy holds.
	reboot(t, m)
	if err := start(m, thisBoot); !errors.Is(err, ErrSameBoot) {
		t.Fatalf("Check in the same boot, the tmpfs copy gone: %v, want ErrSameBoot", err)
	}
}

func TestMarkerFromAnEarlierBootIsRemoved(t *testing.T) {
	for _, leftover := range []string{"", "half a marker", string(content(earlierBoot))} {
		m := places(t)
		if err := m.Write(earlierBoot); err != nil {
			t.Fatal(err)
		}
		if leftover != "" { // what an interrupted disk write left beside it
			if err := os.WriteFile(filepath.Join(m.StateDir, tmpName(earlierBoot)), []byte(leftover), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		reboot(t, m)
		if err := start(m, thisBoot); err != nil {
			t.Fatalf("Check after a restart, leftover %q: %v, want nil", leftover, err)
		}
		for _, name := range []string{filepath.Join(m.StateDir, Name), filepath.Join(m.StateDir, tmpName(earlierBoot))} {
			if exists(t, name) {
				t.Errorf("leftover %q: %s was not removed", leftover, name)
			}
		}
		if err := start(m, thisBoot); err != nil {
			t.Fatalf("second Check: %v", err)
		}
	}
}

func TestFailedDiskWriteLeavesTheTmpfsCopy(t *testing.T) {
	for _, op := range []string{"MkdirAll", "WriteFile", "Sync", "Rename", "SyncDir"} {
		t.Run(op, func(t *testing.T) {
			m := places(t)
			bad := m.with(failFS{fails: map[[2]string]bool{{op, m.StateDir}: true}})
			err := bad.Write(thisBoot)
			if err == nil || errors.Is(err, ErrNotWritten) || !errors.Is(err, errInjected) || !strings.Contains(err.Error(), "tmpfs only") {
				t.Fatalf("Write with the disk failing: %v; want the tmpfs copy kept and the disk's error", err)
			}
			if !exists(t, m.tmpfsName()) {
				t.Fatal("no marker on the tmpfs")
			}
			// A failed attempt keeps what it left: the temporary file, unless the
			// directory failed (nothing was written) or only its sync did (the file
			// was renamed into place).
			wantTmp := op == "WriteFile" || op == "Sync" || op == "Rename"
			if kept := exists(t, filepath.Join(m.StateDir, tmpName(thisBoot))); kept != wantTmp {
				t.Errorf("the temporary file kept: %v, want %v", kept, wantTmp)
			}
			// The disk works again at the next start: it is refused, by the temporary
			// file the disk write left if any, which Check reads first.
			if err := start(m, thisBoot); !errors.Is(err, ErrSameBoot) {
				t.Fatalf("Check: %v, want ErrSameBoot", err)
			} else if wantTmp && !strings.Contains(err.Error(), tmpName(thisBoot)) {
				t.Fatalf("Check: %v, want the refusal to name the temporary file %s", err, tmpName(thisBoot))
			}
			// Without that file, the tmpfs copy alone refuses it.
			if err := os.Remove(filepath.Join(m.StateDir, tmpName(thisBoot))); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if err := start(m, thisBoot); !errors.Is(err, ErrSameBoot) || !strings.Contains(err.Error(), m.tmpfsName()) {
				t.Fatalf("Check with the temporary file gone: %v, want ErrSameBoot from %s", err, m.tmpfsName())
			}
			// After a restart of the machine, which empties the tmpfs, nothing the
			// failed write left on disk refuses the start.
			reboot(t, m)
			if err := start(m, laterBoot); err != nil {
				t.Fatalf("Check after a restart: %v", err)
			}
		})
	}
}

func TestFailedTmpfsWriteLeavesTheDiskCopy(t *testing.T) {
	m := places(t)
	bad := m.with(failFS{fails: map[[2]string]bool{{"WriteFile", m.TmpfsDir}: true}})
	if err := bad.Write(thisBoot); err == nil || errors.Is(err, ErrNotWritten) || !strings.Contains(err.Error(), "disk only") {
		t.Fatalf("Write with the tmpfs failing: %v; want the disk copy kept", err)
	}
	// The failed write left half a marker on the tmpfs: it refuses the start, as an
	// unreadable marker does, and the tmpfs empties at the next restart.
	if err := start(m, thisBoot); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("Check: %v, want ErrUnreadable", err)
	}
	reboot(t, m)
	if err := start(m, thisBoot); !errors.Is(err, ErrSameBoot) {
		t.Fatalf("Check with the disk copy alone: %v, want ErrSameBoot", err)
	}
	// A tmpfs directory that is not on a tmpfs gets no copy, and the disk one holds.
	m = places(t)
	if err := m.with(failFS{notTmpfs: true}).Write(thisBoot); !errors.Is(err, ErrNotTmpfs) || errors.Is(err, ErrNotWritten) {
		t.Fatalf("Write with no tmpfs: %v, want ErrNotTmpfs and the disk copy", err)
	}
	if exists(t, m.tmpfsName()) || !exists(t, filepath.Join(m.StateDir, Name)) {
		t.Fatal("the marker is not on disk alone")
	}
}

func TestBothWritesFailing(t *testing.T) {
	m := places(t)
	bad := m.with(failFS{fails: map[[2]string]bool{{"WriteFile", m.StateDir}: true, {"MkdirAll", m.TmpfsDir}: true}})
	err := bad.Write(thisBoot)
	if !errors.Is(err, ErrNotWritten) || !errors.Is(err, errInjected) {
		t.Fatalf("Write with both places failing: %v; want ErrNotWritten", err)
	}
	if !strings.Contains(err.Error(), m.StateDir) || !strings.Contains(err.Error(), m.TmpfsDir) {
		t.Fatalf("Write's error does not name both places: %v", err)
	}
}

func TestUnreadableMarkerRefusesTheStart(t *testing.T) {
	cases := map[string]string{
		"empty":                  "",
		"header only":            header,
		"cut inside the boot ID": header + "boot_id " + thisBoot[:20],
		"no final newline":       header + "boot_id " + thisBoot,
		"another format":         "geodispatch wal-unsafe v2\nboot_id " + thisBoot + "\n",
		"not a UUID":             header + "boot_id not-a-boot-id\n",
		"something after it":     header + "boot_id " + thisBoot + "\nmore\n",
	}
	for name, body := range cases {
		for _, where := range []string{"tmpfs", "disk"} {
			t.Run(name+" on "+where, func(t *testing.T) {
				m := places(t)
				marker := map[string]string{"tmpfs": m.tmpfsName(), "disk": filepath.Join(m.StateDir, Name)}[where]
				if err := os.MkdirAll(filepath.Dir(marker), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(marker, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := start(m, earlierBoot); !errors.Is(err, ErrUnreadable) || !strings.Contains(err.Error(), marker) {
					t.Fatalf("Check: %v, want ErrUnreadable naming the file", err)
				}
				if !exists(t, marker) {
					t.Fatal("Check removed a marker it could not read")
				}
			})
		}
	}
	t.Run("read fails", func(t *testing.T) {
		m := places(t)
		if err := m.Write(thisBoot); err != nil {
			t.Fatal(err)
		}
		bad := m.with(failFS{fails: map[[2]string]bool{{"ReadFile", m.StateDir}: true}})
		reboot(t, m)
		if err := start(bad, earlierBoot); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("Check: %v, want ErrUnreadable", err)
		}
	})
	t.Run("a directory", func(t *testing.T) {
		m := places(t)
		if err := os.MkdirAll(filepath.Join(m.StateDir, Name), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := start(m, earlierBoot); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("Check: %v, want ErrUnreadable", err)
		}
	})
	t.Run("a dangling link", func(t *testing.T) {
		m := places(t)
		if err := os.MkdirAll(m.StateDir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(m.StateDir, "gone"), filepath.Join(m.StateDir, Name)); err != nil {
			t.Fatal(err)
		}
		if err := start(m, earlierBoot); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("Check: %v, want ErrUnreadable", err)
		}
	})
	t.Run("the state directory is a file", func(t *testing.T) {
		m := places(t)
		if err := os.WriteFile(m.StateDir, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if lock, err := m.Check(earlierBoot); err == nil || lock != nil || !strings.Contains(err.Error(), "the state directory") {
			t.Fatalf("Check: %v, want a refusal at the state directory", err)
		}
	})
}

func TestThisBootAnywhereRefusesTheStart(t *testing.T) {
	// An earlier boot's marker on the tmpfs, read first, and this boot's on disk (as if
	// the tmpfs were not emptied): the start is refused, and the earlier marker is not
	// removed before the refusal either.
	m := places(t)
	if err := m.Write(earlierBoot); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.StateDir, Name), content(thisBoot), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := start(m, thisBoot); !errors.Is(err, ErrSameBoot) {
		t.Fatalf("Check: %v, want ErrSameBoot", err)
	}
	if !exists(t, m.tmpfsName()) {
		t.Fatal("Check removed a marker before refusing the start")
	}
	// This boot's temporary disk file, whole or cut short, and nothing else: as when
	// the tmpfs copy was lost with the container and the disk write was killed.
	for _, body := range [][]byte{content(thisBoot), content(thisBoot)[:10], nil} {
		m = places(t)
		if err := os.MkdirAll(m.StateDir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(m.StateDir, tmpName(thisBoot)), body, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := start(m, thisBoot); !errors.Is(err, ErrSameBoot) {
			t.Fatalf("Check with this boot's temporary disk marker %q: %v, want ErrSameBoot", body, err)
		}
	}
	// This boot's on the tmpfs, beside an earlier boot's temporary disk file, which is
	// read first: it stays.
	m = places(t)
	if err := os.MkdirAll(m.StateDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.StateDir, tmpName(earlierBoot)), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(thisBoot); err != nil {
		t.Fatal(err)
	}
	if err := start(m, thisBoot); !errors.Is(err, ErrSameBoot) {
		t.Fatalf("Check: %v, want ErrSameBoot", err)
	}
	if !exists(t, filepath.Join(m.StateDir, tmpName(earlierBoot))) {
		t.Fatal("Check removed the earlier temporary file before refusing the start")
	}
}

func TestFailedRemovalRefusesTheStart(t *testing.T) {
	m := places(t)
	if err := m.Write(earlierBoot); err != nil {
		t.Fatal(err)
	}
	reboot(t, m)
	bad := m.with(failFS{fails: map[[2]string]bool{{"Remove", m.StateDir}: true}})
	if err := start(bad, thisBoot); !errors.Is(err, errInjected) {
		t.Fatalf("Check with the removal failing: %v, want its error", err)
	}
	bad = m.with(failFS{fails: map[[2]string]bool{{"SyncDir", m.StateDir}: true}})
	if err := start(bad, thisBoot); !errors.Is(err, errInjected) {
		t.Fatalf("Check with the removal's sync failing: %v, want its error", err)
	}
}

func TestStateDirectoryIsLocked(t *testing.T) {
	m := places(t)
	lock, err := m.Check(thisBoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Check(thisBoot); !errors.Is(err, ErrInUse) {
		t.Fatalf("a second Check while the first holds the lock: %v, want ErrInUse", err)
	}
	if err := m.Write(thisBoot); err != nil { // the replica holding the lock fails
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	// A refused Check releases the lock: the next one is refused for the marker again.
	for i := range 2 {
		if _, err := m.Check(thisBoot); !errors.Is(err, ErrSameBoot) {
			t.Fatalf("Check %d after the holder exited: %v, want ErrSameBoot", i, err)
		}
	}
}

func TestNotTmpfsRefusesTheStart(t *testing.T) {
	m := places(t)
	if err := start(m.with(failFS{notTmpfs: true}), thisBoot); !errors.Is(err, ErrNotTmpfs) {
		t.Fatalf("Check with a tmpfs directory not on a tmpfs: %v, want ErrNotTmpfs", err)
	}
}

func TestIsTmpfs(t *testing.T) {
	if ok, err := (OS{}).IsTmpfs("/dev/shm"); !ok || err != nil {
		t.Errorf("/dev/shm: %v, %v; want a tmpfs", ok, err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := (OS{}).IsTmpfs(wd); ok || err != nil {
		t.Errorf("the source directory %s: %v, %v; want not a tmpfs", wd, ok, err)
	}
}

func TestBadConfigIsRefused(t *testing.T) {
	t.Chdir(t.TempDir()) // the relative directories below, if made, are made here
	m := places(t)
	for _, id := range []string{"", "x", strings.ToUpper(thisBoot), thisBoot + "\n"} {
		if err := m.Write(id); err == nil {
			t.Errorf("Write(%q) accepted", id)
		}
		if _, err := m.Check(id); err == nil {
			t.Errorf("Check(%q) accepted", id)
		}
	}
	for _, c := range []struct {
		m        Marker
		relative bool
	}{
		{m: Marker{FS: OS{}, ID: "r1", StateDir: m.StateDir}},
		{m: Marker{FS: OS{}, ID: "r1", TmpfsDir: m.TmpfsDir}},
		{m: Marker{FS: OS{}, ID: "r1", StateDir: m.StateDir, TmpfsDir: m.StateDir + "/"}},
		{m: Marker{FS: OS{}, ID: "r1", StateDir: m.StateDir, TmpfsDir: filepath.Join(m.StateDir, "run")}},
		{m: Marker{FS: OS{}, ID: "r1", StateDir: filepath.Join(m.TmpfsDir, "state"), TmpfsDir: m.TmpfsDir}},
		{m: Marker{FS: OS{}, StateDir: m.StateDir, TmpfsDir: m.TmpfsDir}},
		{m: Marker{FS: OS{}, ID: "R1", StateDir: m.StateDir, TmpfsDir: m.TmpfsDir}},
		{m: Marker{FS: OS{}, ID: "../r1", StateDir: m.StateDir, TmpfsDir: m.TmpfsDir}},
		{m: Marker{FS: OS{}, ID: "r1", StateDir: "state", TmpfsDir: m.TmpfsDir}, relative: true},
		{m: Marker{FS: OS{}, ID: "r1", StateDir: m.StateDir, TmpfsDir: "run"}, relative: true},
	} {
		err := c.m.Write(thisBoot)
		if !errors.Is(err, ErrNotWritten) {
			t.Errorf("Write with %+v: %v, want ErrNotWritten", c.m, err)
		}
		if c.relative && (err == nil || !strings.Contains(err.Error(), "absolute")) {
			t.Errorf("Write with %+v: %v, want a relative directory refused", c.m, err)
		}
		if _, err := c.m.Check(thisBoot); err == nil {
			t.Errorf("Check with %+v accepted", c.m)
		} else if c.relative && !strings.Contains(err.Error(), "absolute") {
			t.Errorf("Check with %+v: %v, want a relative directory refused", c.m, err)
		}
	}
	if exists(t, m.StateDir) || exists(t, m.TmpfsDir) || exists(t, "state") || exists(t, "run") {
		t.Error("a refused call made a directory")
	}
}

func TestBootIDIsTheKernels(t *testing.T) {
	id, err := BootID()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(BootIDFile)
	if err != nil || strings.TrimSpace(string(b)) != id {
		t.Fatalf("BootID %q is not the kernel's %q (%v)", id, b, err)
	}
}

// TestExitIsNonZero runs Exit in a child process, as a replica does on ErrUnsafe, and
// checks the process's exit status, what it said, and that the next start is refused.
func TestExitIsNonZero(t *testing.T) {
	if mode := os.Getenv("BOOTMARK_TEST_EXIT"); mode != "" {
		m := Marker{FS: OS{}, ID: "r1", StateDir: os.Getenv("BOOTMARK_STATE"), TmpfsDir: os.Getenv("BOOTMARK_TMPFS")}
		if mode == "both-fail" {
			m.FS = failFS{fails: map[[2]string]bool{{"MkdirAll", m.StateDir}: true, {"MkdirAll", m.TmpfsDir}: true}}
		}
		os.Exit(m.Exit(thisBoot, errors.New("planted sync failure"), os.Stderr))
	}
	for mode, want := range map[string]string{"written": "keeps it closed until the machine restarts", "both-fail": "WARNING"} {
		t.Run(mode, func(t *testing.T) {
			m := places(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestExitIsNonZero$", "-test.count=1")
			cmd.Env = append(os.Environ(), "BOOTMARK_TEST_EXIT="+mode, "BOOTMARK_STATE="+m.StateDir, "BOOTMARK_TMPFS="+m.TmpfsDir)
			var stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = io.Discard, &stderr
			err := cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() == 0 || ctx.Err() != nil {
				t.Fatalf("the child: %v, want a non-zero exit; it said: %s", err, stderr.String())
			}
			if !strings.Contains(stderr.String(), want) || !strings.Contains(stderr.String(), "planted sync failure") {
				t.Fatalf("the child said %q, want %q and the log's error", stderr.String(), want)
			}
			wantStart := ErrSameBoot
			if mode == "both-fail" {
				wantStart = nil
			} else if !exists(t, m.tmpfsName()) || !exists(t, filepath.Join(m.StateDir, Name)) {
				t.Fatal("the child did not leave both copies")
			}
			if err := start(m, thisBoot); !errors.Is(err, wantStart) {
				t.Fatalf("the next start: %v, want %v", err, wantStart)
			}
		})
	}
}

func TestReplicasShareTheTmpfs(t *testing.T) {
	a := places(t)
	b := a
	b.ID, b.StateDir = "r2", filepath.Join(t.TempDir(), "state")
	if err := a.Write(thisBoot); err != nil {
		t.Fatal(err)
	}
	if err := start(a, thisBoot); !errors.Is(err, ErrSameBoot) {
		t.Fatalf("r1's start: %v, want ErrSameBoot", err)
	}
	if err := start(b, thisBoot); err != nil {
		t.Fatalf("r2's start, after r1 failed: %v, want nil", err)
	}
	if err := b.Write(earlierBoot); err != nil {
		t.Fatal(err)
	}
	if err := start(b, thisBoot); err != nil { // removes r2's earlier marker only
		t.Fatal(err)
	}
	if !exists(t, a.tmpfsName()) {
		t.Fatal("r2's start removed r1's marker")
	}
	if exists(t, b.tmpfsName()) {
		t.Fatal("r2's earlier marker on the tmpfs was not removed")
	}
}

// slowFS counts the WriteFile calls in progress at once.
type slowFS struct {
	OS
	now, most *atomic.Int32
}

func (f slowFS) WriteFile(name string, data []byte, sync bool) error {
	n := f.now.Add(1)
	defer f.now.Add(-1)
	for {
		m := f.most.Load()
		if n <= m || f.most.CompareAndSwap(m, n) {
			break
		}
	}
	time.Sleep(5 * time.Millisecond)
	return f.OS.WriteFile(name, data, sync)
}

func TestWritesDoNotOverlap(t *testing.T) {
	var now, most atomic.Int32
	m := places(t).with(slowFS{now: &now, most: &most})
	var wg sync.WaitGroup
	for range 4 { // two calls that both got ErrUnsafe, and more
		wg.Go(func() {
			if err := m.Write(thisBoot); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if most.Load() != 1 {
		t.Fatalf("%d writes at once, want 1", most.Load())
	}
	if err := start(m.with(OS{}), thisBoot); !errors.Is(err, ErrSameBoot) {
		t.Fatalf("Check: %v, want ErrSameBoot", err)
	}
}

func TestWriteDoesNotFollowLinks(t *testing.T) {
	m := places(t)
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(elsewhere, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(m.TmpfsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, m.tmpfsName()); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(thisBoot); err == nil || errors.Is(err, ErrNotWritten) || !strings.Contains(err.Error(), "disk only") {
		t.Fatalf("Write over a link: %v, want the disk copy alone", err)
	}
	if b, err := os.ReadFile(elsewhere); err != nil || string(b) != "keep" {
		t.Fatalf("the link's target was written: %q, %v", b, err)
	}
}

func TestExitWarnsWhenNothingWasWritten(t *testing.T) {
	t.Chdir(t.TempDir()) // the relative directory below, if made, is made here
	m := places(t)
	relative := m
	relative.TmpfsDir = "run"
	for _, c := range []struct {
		m      Marker
		bootID string
	}{{m, "not a boot ID"}, {relative, thisBoot}} {
		var out bytes.Buffer
		if code := c.m.Exit(c.bootID, errors.New("planted sync failure"), &out); code == 0 {
			t.Fatal("Exit returned 0")
		}
		if !strings.Contains(out.String(), "WARNING") {
			t.Fatalf("Exit with %+v, boot %q said %q, want a warning: nothing was written", c.m, c.bootID, out.String())
		}
	}
	if exists(t, "run") {
		t.Error("Exit made a relative directory")
	}
}

func TestLockFileIsNotALink(t *testing.T) {
	m := places(t)
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.MkdirAll(m.StateDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(m.StateDir, lockName)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Check(thisBoot); !errors.Is(err, syscall.ELOOP) || !strings.Contains(err.Error(), "remove it") {
		t.Fatalf("Check with a link at the lock file: %v, want ELOOP and what to do", err)
	}
	if exists(t, elsewhere) {
		t.Fatal("the link's target was created")
	}
}
