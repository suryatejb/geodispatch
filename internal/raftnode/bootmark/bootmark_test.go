package bootmark

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	thisBoot    = "0b5c2f9e-6a1d-4c3e-9f7a-2d8e4b6c1a3f"
	earlierBoot = "7e1a9c3b-2f4d-4b6e-8a0c-5d3f1e9b7c2a"
)

// failFS is the real file system with some calls made to fail: op names the call
// ("MkdirAll", "WriteFile", "ReadFile" or "Remove"), dir the directory it fails in.
type failFS struct {
	OS
	fails map[[2]string]bool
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

func (f failFS) WriteFile(name string, data []byte) error {
	if f.fail("WriteFile", name) {
		return errInjected
	}
	return f.OS.WriteFile(name, data)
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

// places returns a state directory and a stand-in for the tmpfs directory, neither made
// yet, as on a replica's first start.
func places(t *testing.T) (state, tmpfs string) {
	root := t.TempDir()
	return filepath.Join(root, "state"), filepath.Join(root, "run", "geodispatch")
}

func exists(t *testing.T, name string) bool {
	t.Helper()
	_, err := os.Stat(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func TestMarkerOnDiskRefusesTheSameBoot(t *testing.T) {
	state, tmpfs := places(t)
	m := Marker{FS: OS{}, Dirs: []string{state, tmpfs}}
	if err := m.Check(thisBoot); err != nil {
		t.Fatalf("Check with no marker: %v", err)
	}
	dir, err := m.Write(thisBoot)
	if err != nil || dir != state {
		t.Fatalf("Write: %q, %v; want the state directory", dir, err)
	}
	if !exists(t, filepath.Join(state, Name)) || exists(t, filepath.Join(tmpfs, Name)) {
		t.Fatal("the marker is not in the state directory alone")
	}
	for i := range 2 { // and again: Check must not remove a marker of this boot
		if err := m.Check(thisBoot); !errors.Is(err, ErrSameBoot) {
			t.Fatalf("Check %d in the same boot: %v, want ErrSameBoot", i, err)
		}
	}
}

func TestMarkerFromAnEarlierBootIsRemoved(t *testing.T) {
	state, tmpfs := places(t)
	m := Marker{FS: OS{}, Dirs: []string{state, tmpfs}}
	for _, dir := range m.Dirs { // a marker in both places, as no single Write leaves
		if _, err := (Marker{FS: OS{}, Dirs: []string{dir}}).Write(earlierBoot); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Check(thisBoot); err != nil {
		t.Fatalf("Check after a restart: %v, want nil", err)
	}
	for _, dir := range m.Dirs {
		if exists(t, filepath.Join(dir, Name)) {
			t.Errorf("the earlier boot's marker in %s was not removed", dir)
		}
	}
	if err := m.Check(thisBoot); err != nil {
		t.Fatalf("second Check: %v", err)
	}
}

func TestFailedDiskWriteUsesTheTmpfs(t *testing.T) {
	for _, op := range []string{"MkdirAll", "WriteFile"} {
		t.Run(op, func(t *testing.T) {
			state, tmpfs := places(t)
			bad := Marker{FS: failFS{fails: map[[2]string]bool{{op, state}: true}}, Dirs: []string{state, tmpfs}}
			dir, err := bad.Write(thisBoot)
			if err != nil || dir != tmpfs {
				t.Fatalf("Write with the disk failing: %q, %v; want the tmpfs", dir, err)
			}
			if !exists(t, filepath.Join(tmpfs, Name)) {
				t.Fatal("no marker on the tmpfs")
			}
			// The disk works again at the next start, and holds no marker: the one
			// on the tmpfs still refuses the start.
			good := Marker{FS: OS{}, Dirs: []string{state, tmpfs}}
			if err := good.Check(thisBoot); !errors.Is(err, ErrSameBoot) {
				t.Fatalf("Check: %v, want ErrSameBoot", err)
			}
			// After a restart of the machine, which empties the tmpfs.
			if err := os.RemoveAll(tmpfs); err != nil {
				t.Fatal(err)
			}
			if err := good.Check(earlierBoot); err != nil {
				t.Fatalf("Check after a restart: %v", err)
			}
		})
	}
}

func TestBothWritesFailing(t *testing.T) {
	state, tmpfs := places(t)
	m := Marker{FS: failFS{fails: map[[2]string]bool{{"WriteFile", state}: true, {"MkdirAll", tmpfs}: true}},
		Dirs: []string{state, tmpfs}}
	dir, err := m.Write(thisBoot)
	if err == nil || dir != "" {
		t.Fatalf("Write with both places failing: %q, %v; want an error", dir, err)
	}
	if !errors.Is(err, errInjected) || !strings.Contains(err.Error(), state) || !strings.Contains(err.Error(), tmpfs) {
		t.Fatalf("Write's error does not name both places: %v", err)
	}
}

func TestUnreadableMarkerRefusesTheStart(t *testing.T) {
	cases := map[string]string{
		"empty, as a write cut short leaves it": "",
		"header only":                           header,
		"cut inside the boot ID":                header + "boot_id " + thisBoot[:20],
		"no final newline":                      header + "boot_id " + thisBoot,
		"another format":                        "geodispatch wal-unsafe v2\nboot_id " + thisBoot + "\n",
		"not a UUID":                            header + "boot_id not-a-boot-id\n",
		"something after it":                    header + "boot_id " + thisBoot + "\nmore\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			state, tmpfs := places(t)
			if err := os.MkdirAll(tmpfs, 0o750); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(tmpfs, Name) // on the tmpfs: Check must look there too
			if err := os.WriteFile(marker, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			m := Marker{FS: OS{}, Dirs: []string{state, tmpfs}}
			if err := m.Check(earlierBoot); !errors.Is(err, ErrUnreadable) || !strings.Contains(err.Error(), marker) {
				t.Fatalf("Check: %v, want ErrUnreadable naming the file", err)
			}
			if !exists(t, marker) {
				t.Fatal("Check removed a marker it could not read")
			}
		})
	}
	t.Run("read fails", func(t *testing.T) {
		state, tmpfs := places(t)
		if _, err := (Marker{FS: OS{}, Dirs: []string{state}}).Write(thisBoot); err != nil {
			t.Fatal(err)
		}
		m := Marker{FS: failFS{fails: map[[2]string]bool{{"ReadFile", state}: true}}, Dirs: []string{state, tmpfs}}
		if err := m.Check(earlierBoot); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("Check: %v, want ErrUnreadable", err)
		}
	})
}

func TestThisBootAnywhereRefusesTheStart(t *testing.T) {
	// An earlier boot's marker on disk and this boot's on the tmpfs: the start is
	// refused, and the earlier marker is not removed before the refusal either.
	state, tmpfs := places(t)
	if _, err := (Marker{FS: OS{}, Dirs: []string{state}}).Write(earlierBoot); err != nil {
		t.Fatal(err)
	}
	if _, err := (Marker{FS: OS{}, Dirs: []string{tmpfs}}).Write(thisBoot); err != nil {
		t.Fatal(err)
	}
	m := Marker{FS: OS{}, Dirs: []string{state, tmpfs}}
	if err := m.Check(thisBoot); !errors.Is(err, ErrSameBoot) {
		t.Fatalf("Check: %v, want ErrSameBoot", err)
	}
	if !exists(t, filepath.Join(state, Name)) {
		t.Fatal("Check removed a marker before refusing the start")
	}
}

func TestFailedRemovalRefusesTheStart(t *testing.T) {
	state, tmpfs := places(t)
	if _, err := (Marker{FS: OS{}, Dirs: []string{state}}).Write(earlierBoot); err != nil {
		t.Fatal(err)
	}
	m := Marker{FS: failFS{fails: map[[2]string]bool{{"Remove", state}: true}}, Dirs: []string{state, tmpfs}}
	if err := m.Check(thisBoot); !errors.Is(err, errInjected) {
		t.Fatalf("Check with the removal failing: %v, want its error", err)
	}
}

func TestBadBootIDsAreRefused(t *testing.T) {
	state, tmpfs := places(t)
	m := Marker{FS: OS{}, Dirs: []string{state, tmpfs}}
	for _, id := range []string{"", "x", strings.ToUpper(thisBoot), thisBoot + "\n"} {
		if _, err := m.Write(id); err == nil {
			t.Errorf("Write(%q) accepted", id)
		}
		if err := m.Check(id); err == nil {
			t.Errorf("Check(%q) accepted", id)
		}
	}
	if _, err := (Marker{FS: OS{}}).Write(thisBoot); err == nil {
		t.Error("Write with no directory accepted")
	}
	if err := (Marker{FS: OS{}}).Check(thisBoot); err == nil {
		t.Error("Check with no directory accepted")
	}
	if exists(t, state) || exists(t, tmpfs) {
		t.Error("a refused call made a directory")
	}
}

func TestBootIDIsTheKernels(t *testing.T) {
	id, err := BootID()
	if err != nil {
		t.Fatal(err)
	}
	again, err := BootID()
	if err != nil || again != id {
		t.Fatalf("BootID changed within one boot: %q, then %q, %v", id, again, err)
	}
	b, err := os.ReadFile(BootIDFile)
	if err != nil || strings.TrimSpace(string(b)) != id {
		t.Fatalf("BootID %q is not the kernel's %q (%v)", id, b, err)
	}
}
