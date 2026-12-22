package wal

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

const dir = "/wal"

func ents(term uint64, from, to uint64) []Entry {
	var out []Entry
	for i := from; i <= to; i++ {
		out = append(out, Entry{Index: i, Term: term, Type: uint32(i % 2), Data: fmt.Appendf(nil, "entry %d of term %d", i, term)})
	}
	return out
}

// tb is what the helpers need of a *testing.T, *testing.F or *rapid.T.
type tb interface {
	Helper()
	Fatalf(format string, args ...any)
}

// open opens the log in dir, creating it if there is none.
func open(t tb, fsys FS, opt Options) (*Log, State) {
	t.Helper()
	opt.Create = true
	l, st, err := Open(fsys, dir, opt)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return l, st
}

// reopen opens a log that must exist.
func reopen(t tb, fsys FS, opt Options) (*Log, State) {
	t.Helper()
	opt.Create = false
	l, st, err := Open(fsys, dir, opt)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return l, st
}

func save(t tb, l *Log, hs HardState, es []Entry) {
	t.Helper()
	if err := l.Save(hs, es); err != nil {
		t.Fatalf("Save(%+v, %d entries from %d): %v", hs, len(es), firstIndex(es), err)
	}
}

func closeLog(t tb, l *Log) {
	t.Helper()
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func firstIndex(es []Entry) uint64 {
	if len(es) == 0 {
		return 0
	}
	return es[0].Index
}

func sameState(a, b State) bool {
	if len(a.Entries) == 0 && len(b.Entries) == 0 {
		a.Entries, b.Entries = nil, nil
	}
	if len(a.SnapData) == 0 && len(b.SnapData) == 0 {
		a.SnapData, b.SnapData = nil, nil
	}
	return reflect.DeepEqual(a, b)
}

// What was saved is what Open returns, on the real file system and on the test one.
func TestSaveAndOpen(t *testing.T) {
	for name, fsys := range map[string]FS{"os": OS{}, "crashfs": newCrashFS()} {
		t.Run(name, func(t *testing.T) {
			d := dir
			if name == "os" {
				d = filepath.Join(t.TempDir(), "wal")
			}
			l, st, err := Open(fsys, d, Options{Create: true})
			if err != nil || !sameState(st, State{}) {
				t.Fatalf("a new log: %+v, %v", st, err)
			}
			save(t, l, HardState{Term: 1, Vote: 2}, ents(1, 1, 3))
			save(t, l, HardState{Term: 1, Vote: 2, Commit: 3}, ents(1, 4, 5))
			if err := l.SaveSnapshot(Snap{Index: 3, Term: 1}, []byte("state up to 3")); err != nil {
				t.Fatal(err)
			}
			save(t, l, HardState{}, ents(2, 6, 6))
			closeLog(t, l)
			l, got, err := Open(fsys, d, Options{})
			if err != nil {
				t.Fatal(err)
			}
			closeLog(t, l)
			want := State{HardState: HardState{Term: 1, Vote: 2, Commit: 3}, Snap: Snap{Index: 3, Term: 1},
				SnapData: []byte("state up to 3"), Entries: append(ents(1, 4, 5), ents(2, 6, 6)...)}
			if !sameState(got, want) {
				t.Errorf("reopened: %+v\nwant %+v", got, want)
			}
		})
	}
}

// A replica that has run before must find its log: Open creates one only when asked,
// and a new log's directory survives a power cut once Open returns.
func TestNoLog(t *testing.T) {
	fsys := newCrashFS()
	if _, _, err := Open(fsys, dir, Options{}); !errors.Is(err, ErrNoLog) {
		t.Fatalf("Open with no log: %v, want ErrNoLog", err)
	}
	l, _ := open(t, fsys, Options{})
	save(t, l, HardState{Term: 1, Vote: 2}, nil)
	fsys.crash()
	_, st, err := Open(fsys, dir, Options{})
	if err != nil || st.HardState != (HardState{Term: 1, Vote: 2}) {
		t.Fatalf("after a power cut: %+v, %v; the vote must survive", st, err)
	}
}

// A new log is made only when asked for: a directory that exists but holds no log, or
// only what an interrupted first Open left, is not taken as "new", and Open changes
// nothing in it.
func TestEmptyDirectoryIsNotNew(t *testing.T) {
	fsys := newCrashFS()
	if err := fsys.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	for _, leftover := range []string{"", segName(1) + tmpSuffix} {
		if leftover != "" {
			f, err := fsys.Create(path.Join(dir, leftover))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write([]byte("half a header")); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		holding := "nothing"
		if leftover != "" {
			holding = leftover
		}
		before := fsys.dump()
		if _, _, err := Open(fsys, dir, Options{}); !errors.Is(err, ErrNoLog) {
			t.Errorf("Open of a directory holding %s, without Create: %v, want ErrNoLog", holding, err)
		}
		if after := fsys.dump(); !reflect.DeepEqual(after, before) {
			t.Errorf("Open without Create changed the directory holding %s:\n%v\nwas\n%v", holding, after, before)
		}
	}

	d := t.TempDir() // exists, and is empty
	if _, _, err := Open(OS{}, d, Options{}); !errors.Is(err, ErrNoLog) {
		t.Errorf("Open of an empty directory on disk, without Create: %v, want ErrNoLog", err)
	}
	if names, err := (OS{}).ReadDir(d); err != nil || len(names) != 0 {
		t.Errorf("Open without Create left %v in an empty directory (%v)", names, err)
	}
}

// A new leader's entries replace a tail that was not committed; a committed entry can
// only be written again unchanged.
func TestUncommittedTailIsReplaced(t *testing.T) {
	fsys := newCrashFS()
	l, _ := open(t, fsys, Options{})
	save(t, l, HardState{Term: 1, Commit: 2}, ents(1, 1, 5))
	save(t, l, HardState{Term: 2, Commit: 2}, nil)
	save(t, l, HardState{}, ents(2, 3, 4))
	if err := l.Save(HardState{}, ents(3, 2, 2)); !errors.Is(err, errCommittedChanged) || errors.Is(err, ErrCorrupt) {
		t.Errorf("changing a committed entry: %v, want errCommittedChanged alone", err)
	}
	save(t, l, HardState{}, ents(1, 2, 2)) // the same entry again
	closeLog(t, l)
	_, st := reopen(t, fsys, Options{})
	want := append(ents(1, 1, 2), ents(2, 3, 4)...)
	if !reflect.DeepEqual(st.Entries, want) {
		t.Errorf("entries %+v, want %+v", st.Entries, want)
	}
}

// Each refused Save names its reason, writes nothing, and leaves the log in memory as
// it is on disk.
func TestBadSavesAreRefused(t *testing.T) {
	cases := map[string]struct {
		hs       HardState
		es       []Entry
		maxFrame int // if set, the frame limit for this case
		want     error
	}{
		"gap":                         {hs: HardState{}, es: ents(2, 7, 7), want: errGap},
		"out of order":                {es: []Entry{ents(2, 6, 6)[0], ents(2, 8, 8)[0]}, want: errOutOfOrder},
		"out of order, after a match": {es: []Entry{ents(2, 5, 5)[0], ents(2, 4, 4)[0]}, want: errOutOfOrder},
		"term 0":                      {es: ents(0, 6, 6), want: errTermZero},
		"term goes back":              {es: ents(1, 6, 6), want: errEntryTermBack},
		"in the snapshot":             {es: ents(2, 2, 2), want: errInSnapshot},
		"entry too big":               {es: []Entry{{Index: 6, Term: 2, Data: make([]byte, maxData+1)}}, want: errEntryTooBig},
		"save too big":                {es: ents(2, 6, 8), maxFrame: 100, want: errSaveTooBig},
		"hard term goes back":         {hs: HardState{Term: 1, Vote: 1, Commit: 4}, want: errTermBack},
		"second vote":                 {hs: HardState{Term: 2, Vote: 3, Commit: 4}, want: errSecondVote},
		"commit goes back":            {hs: HardState{Term: 2, Vote: 1, Commit: 3}, want: errCommitBack},
		"commit past the end":         {hs: HardState{Term: 2, Vote: 1, Commit: 6}, want: errCommitPastEnd},
		"committed changed":           {es: ents(3, 4, 4), want: errCommittedChanged},
		"good entry, bad vote":        {hs: HardState{Term: 2, Vote: 3, Commit: 4}, es: ents(2, 6, 6), want: errSecondVote},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fsys := newCrashFS()
			l, _ := open(t, fsys, Options{})
			save(t, l, HardState{Term: 2, Vote: 1}, append(ents(1, 1, 3), ents(2, 4, 5)...))
			save(t, l, HardState{Term: 2, Vote: 1, Commit: 4}, nil)
			if err := l.SaveSnapshot(Snap{Index: 2, Term: 1}, []byte("s")); err != nil {
				t.Fatal(err)
			}
			if c.maxFrame > 0 {
				defer func(old int) { maxFrame = old }(maxFrame)
				maxFrame = c.maxFrame
			}
			before := fsys.dump()
			err := l.Save(c.hs, c.es)
			if !errors.Is(err, c.want) || errors.Is(err, ErrCorrupt) {
				t.Fatalf("got %v, want %v (and not ErrCorrupt)", err, c.want)
			}
			if after := fsys.dump(); !reflect.DeepEqual(after, before) {
				t.Errorf("a refused Save wrote: %s", fsys.files())
			}
			if c.maxFrame > 0 {
				maxFrame = 256 << 20
			}
			// Nothing of the refused Save is in memory, so entry 7 leaves a gap; entry 6 is
			// written, and the log reopens to the state before the refusal plus it.
			if err := l.Save(HardState{}, ents(2, 7, 7)); !errors.Is(err, errGap) {
				t.Errorf("entry 7 after the refusal: %v, want a gap", err)
			}
			save(t, l, HardState{}, ents(2, 6, 6))
			closeLog(t, l)
			_, st := reopen(t, fsys, Options{})
			want := State{HardState: HardState{Term: 2, Vote: 1, Commit: 4}, Snap: Snap{Index: 2, Term: 1},
				SnapData: []byte("s"), Entries: append(ents(1, 3, 3), ents(2, 4, 6)...)}
			if !sameState(st, want) {
				t.Errorf("after the refusal: %+v\nwant %+v", st, want)
			}
		})
	}
}

// A torn last write, however it is torn (cut short at any byte, zeros from any byte, any
// byte changed, or its first bytes never written and its last ones written), is dropped,
// and everything before it is kept; the log then takes new writes.
func TestTornTailIsDropped(t *testing.T) {
	fsys := newCrashFS()
	l, _ := open(t, fsys, Options{})
	save(t, l, HardState{Term: 1, Commit: 1}, ents(1, 1, 2))
	closeLog(t, l)
	name := dir + "/" + segName(1)
	good, _ := fsys.ReadFile(name)
	l, _ = reopen(t, fsys, Options{})
	save(t, l, HardState{}, ents(1, 3, 3))
	closeLog(t, l)
	full, _ := fsys.ReadFile(name)
	for at := len(good); at < len(full); at++ {
		for _, tear := range []string{"cut", "zeros after", "flipped", "zeros before"} {
			var b []byte
			switch tear {
			case "cut":
				b = bytes.Clone(full[:at])
			case "zeros after":
				b = append(bytes.Clone(full[:at]), make([]byte, len(full)-at)...)
			case "flipped":
				b = bytes.Clone(full)
				b[at] ^= 0x40
			case "zeros before":
				b = bytes.Clone(full)
				clear(b[len(good) : at+1])
			}
			f := withFile(name, b)
			l, st, err := Open(f, dir, Options{})
			if err != nil {
				t.Fatalf("%s at %d: %v", tear, at, err)
			}
			if !reflect.DeepEqual(st.Entries, ents(1, 1, 2)) || st.HardState != (HardState{Term: 1, Commit: 1}) {
				t.Fatalf("%s at %d: %+v", tear, at, st)
			}
			save(t, l, HardState{}, ents(1, 3, 3))
			closeLog(t, l)
			if _, st := reopen(t, f, Options{}); !reflect.DeepEqual(st.Entries, ents(1, 1, 3)) {
				t.Fatalf("%s at %d, after a new save: %+v", tear, at, st.Entries)
			}
		}
	}
}

// Damage a crash can't explain stops Open, with a message that says what is wrong:
// dropping a write that was acknowledged could make a replica forget a vote or a
// committed entry.
func TestDamageIsRefused(t *testing.T) {
	build := func() *crashFS {
		fsys := newCrashFS()
		l, _ := open(t, fsys, Options{SegmentSize: 200})
		for i := uint64(1); i <= 12; i++ {
			save(t, l, HardState{Term: 1, Commit: i - 1}, ents(1, i, i))
		}
		if err := l.SaveSnapshot(Snap{Index: 4, Term: 1}, []byte("snap")); err != nil {
			t.Fatal(err)
		}
		closeLog(t, l)
		// The last segment holds several frames, so that damage to its first one is
		// followed by valid ones.
		l, _ = reopen(t, fsys, Options{SegmentSize: 1 << 20})
		save(t, l, HardState{}, ents(1, 13, 13))
		save(t, l, HardState{}, ents(1, 14, 14))
		closeLog(t, l)
		return fsys
	}
	segs := func(f *crashFS) []string {
		names, _ := f.ReadDir(dir)
		var out []string
		for _, n := range names {
			if filepath.Ext(n) == segSuffix {
				out = append(out, dir+"/"+n)
			}
		}
		return out
	}
	lastSeg := func(f *crashFS) *inode { s := segs(f); return f.live[s[len(s)-1]] }
	if n := len(segs(build())); n < 3 {
		t.Fatalf("want at least 3 segments for this test, got %d", n)
	}
	snap := dir + "/" + snapFile(Snap{Index: 4, Term: 1})
	// Each case names the file a person must look at, which the error must name too;
	// "" only where no one file is to blame.
	built := segs(build())
	first, second, last := filepath.Base(built[0]), filepath.Base(built[1]), filepath.Base(built[len(built)-1])
	cases := map[string]struct {
		damage func(f *crashFS)
		want   error
		names  string
	}{
		"byte flipped in an older segment": {func(f *crashFS) { f.live[segs(f)[0]].data[30] ^= 1 }, errDamagedFrame, first},
		"older segment cut short": {func(f *crashFS) {
			n := f.live[segs(f)[0]]
			n.data = n.data[:len(n.data)-3]
		}, errDamagedFrame, first},
		"older segment empty":      {func(f *crashFS) { f.live[segs(f)[1]].data = nil }, errEmptySegment, second},
		"byte flipped mid-segment": {func(f *crashFS) { lastSeg(f).data[frameHeader+2] ^= 1 }, errFrameBeforeValid, last},
		"frame length huge": {func(f *crashFS) {
			copy(lastSeg(f).data, []byte{0xff, 0xff, 0xff, 0xff})
		}, errFrameBeforeValid, last},
		"segment missing":        {func(f *crashFS) { delete(f.live, segs(f)[1]) }, errMissingSegment, second},
		"unknown file":           {func(f *crashFS) { f.live[dir+"/notes.txt"] = &inode{} }, errUnexpectedFile, "notes.txt"},
		"unknown temporary file": {func(f *crashFS) { f.live[dir+"/notes.tmp"] = &inode{} }, errUnexpectedFile, "notes.tmp"},
		"snapshot damaged":       {func(f *crashFS) { f.live[snap].data[5] ^= 1 }, errSnapshotChecksum, filepath.Base(snap)},
		"snapshot missing":       {func(f *crashFS) { delete(f.live, snap) }, errSnapshotUnreadable, filepath.Base(snap)},
		"snapshots but no segment": {func(f *crashFS) {
			for _, s := range segs(f) {
				delete(f.live, s)
			}
		}, errSnapsWithoutSegment, ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := build()
			c.damage(f)
			before := f.dump()
			_, _, err := Open(f, dir, Options{SegmentSize: 200})
			if !errors.Is(err, ErrCorrupt) || !errors.Is(err, c.want) {
				t.Errorf("Open: %v, want ErrCorrupt and %v", err, c.want)
			}
			if c.names != "" && (err == nil || !strings.Contains(err.Error(), c.names)) {
				t.Errorf("Open: %v; the error does not name %s", err, c.names)
			}
			// What a person needs to repair the replica is left as it was.
			if !reflect.DeepEqual(f.dump(), before) {
				t.Error("Open changed the files of a log it refused")
			}
		})
	}
}

// What Open returns must survive a power cut, even if a killed process had left it only
// in the page cache: Raft will treat it as durable.
func TestOpenMakesWhatItReadsDurable(t *testing.T) {
	t.Run("entries", func(t *testing.T) {
		fsys := newCrashFS()
		l, _ := open(t, fsys, Options{})
		save(t, l, HardState{Term: 1, Vote: 1}, ents(1, 1, 2))
		// The write goes through, and the process is killed at the sync. In the model,
		// the cut call and every later one fail until the kill, so Save's error stands
		// for a process that died there and returned nothing: the reopen below is the
		// restart of a killed replica, not one that saw an error.
		fsys.calls = 2
		if err := l.Save(HardState{Term: 1, Vote: 1, Commit: 2}, ents(1, 3, 3)); !errors.Is(err, ErrUnsafe) {
			t.Fatalf("the cut Save: %v, want ErrUnsafe (its cut back fails too)", err)
		}
		fsys.kill()
		_, st := reopen(t, fsys, Options{})
		if len(st.Entries) != 3 {
			t.Fatalf("Open did not see what the killed process wrote: %+v", st)
		}
		fsys.crash()
		if _, again := reopen(t, fsys, Options{}); !sameState(again, st) {
			t.Errorf("after a power cut: %+v\nOpen had returned %+v", again, st)
		}
	})
	t.Run("snapshot", func(t *testing.T) {
		fsys := newCrashFS()
		l, _ := open(t, fsys, Options{})
		save(t, l, HardState{Term: 1, Commit: 3}, ents(1, 1, 3))
		if err := l.SaveSnapshot(Snap{Index: 1, Term: 1}, []byte("one")); err != nil {
			t.Fatal(err)
		}
		// The snapshot's file is written, synced and renamed (4 calls and the directory
		// sync); the record is written; the process is killed at its sync, as above.
		fsys.calls = 7
		if err := l.SaveSnapshot(Snap{Index: 3, Term: 1}, []byte("three")); err == nil {
			t.Fatal("the cut did not come")
		}
		fsys.kill()
		_, st := reopen(t, fsys, Options{})
		if st.Snap.Index != 3 {
			t.Fatalf("Open did not see the snapshot the killed process recorded: %+v", st)
		}
		fsys.crash()
		if _, again := reopen(t, fsys, Options{}); !sameState(again, st) {
			t.Errorf("after a power cut: %+v\nOpen had returned %+v", again, st)
		}
	})
}

// Compact leaves one segment, which holds everything still needed.
func TestCompact(t *testing.T) {
	fsys := newCrashFS()
	l, _ := open(t, fsys, Options{SegmentSize: 150})
	for i := uint64(1); i <= 20; i++ {
		save(t, l, HardState{Term: 1, Commit: i}, ents(1, i, i))
	}
	if err := l.SaveSnapshot(Snap{Index: 15, Term: 1}, []byte("up to 15")); err != nil {
		t.Fatal(err)
	}
	if err := l.Compact(); err != nil {
		t.Fatal(err)
	}
	names, _ := fsys.ReadDir(dir)
	if len(names) != 2 {
		t.Errorf("after Compact: %v, want one segment and one snapshot", names)
	}
	closeLog(t, l)
	_, st := reopen(t, fsys, Options{SegmentSize: 150})
	want := State{HardState: HardState{Term: 1, Commit: 20}, Snap: Snap{Index: 15, Term: 1}, SnapData: []byte("up to 15"), Entries: ents(1, 16, 20)}
	if !sameState(st, want) {
		t.Errorf("after Compact and Open: %+v\nwant %+v", st, want)
	}
}

// A leader's snapshot past the log's end, or one that disagrees with an entry that is
// not committed, replaces the whole log, and raises the commit index to it at once: Raft
// can't restart from a commit index below its snapshot.
func TestLeadersSnapshot(t *testing.T) {
	for name, s := range map[string]Snap{"past the end": {Index: 10, Term: 2}, "inside the log": {Index: 3, Term: 2}} {
		t.Run(name, func(t *testing.T) {
			fsys := newCrashFS()
			l, _ := open(t, fsys, Options{})
			save(t, l, HardState{Term: 1, Commit: 2}, ents(1, 1, 4))
			if err := l.SaveSnapshot(Snap{Index: 2, Term: 5}, nil); !errors.Is(err, errSnapAgainstCommit) || errors.Is(err, ErrCorrupt) {
				t.Errorf("a snapshot that disagrees with a committed entry: %v, want errSnapAgainstCommit alone", err)
			}
			if err := l.SaveSnapshot(s, []byte("leader's")); err != nil {
				t.Fatal(err)
			}
			closeLog(t, l) // no Save after it: the power may go here
			l, st := reopen(t, fsys, Options{})
			want := State{HardState: HardState{Term: 1, Commit: s.Index}, Snap: s, SnapData: []byte("leader's")}
			if !sameState(st, want) {
				t.Errorf("reopened: %+v\nwant %+v", st, want)
			}
			if err := l.SaveSnapshot(Snap{Index: s.Index - 1, Term: 2}, nil); !errors.Is(err, errSnapBack) || errors.Is(err, ErrCorrupt) {
				t.Errorf("a snapshot behind the last one: %v, want errSnapBack alone", err)
			}
			if err := l.SaveSnapshot(Snap{Index: s.Index, Term: 3}, nil); !errors.Is(err, errSnapBack) || errors.Is(err, ErrCorrupt) {
				t.Errorf("a second snapshot at the same index, with another term: %v, want errSnapBack alone", err)
			}
			save(t, l, HardState{Term: 2, Commit: s.Index}, ents(2, s.Index+1, s.Index+1))
			if err := l.Compact(); err != nil {
				t.Fatal(err)
			}
			closeLog(t, l)
			if _, st := reopen(t, fsys, Options{}); st.HardState.Commit != s.Index || len(st.Entries) != 1 {
				t.Errorf("after Compact: %+v", st)
			}
		})
	}
}

// The model the property test checks against: what the log must hold.
type model struct {
	hs   HardState
	snap Snap
	data []byte
	es   []Entry
}

func (m model) last() uint64 { return m.snap.Index + uint64(len(m.es)) }

func (m model) term(i uint64) uint64 {
	if i == m.snap.Index {
		return m.snap.Term
	}
	return m.es[i-m.snap.Index-1].Term
}

func (m model) state() State {
	return State{HardState: m.hs, Snap: m.snap, SnapData: m.data, Entries: m.es}
}

// withEntry is m after the entry e: one that matches the log's entry at its index is
// kept; otherwise it replaces the log from its index on.
func (m model) withEntry(e Entry) model {
	k := e.Index - m.snap.Index - 1
	if e.Index <= m.last() && m.es[k].Term == e.Term {
		return m
	}
	m.es = append(append([]Entry(nil), m.es[:k]...), e)
	return m
}

// A power cut with a given seed keeps the same bytes every time, also when several files
// hold bytes not yet synced, so that the seed of a failing run reproduces it.
func TestCrashIsReproducible(t *testing.T) {
	var first map[string]string
	for run := range 20 {
		fsys := withFile("/d/a", nil)
		fsys.rnd = rand.New(rand.NewPCG(1, 2))
		for _, name := range []string{"/d/a", "/d/b", "/d/c", "/d/e"} {
			f, err := fsys.OpenAppend(name)
			if errors.Is(err, fs.ErrNotExist) {
				f, err = fsys.Create(name)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write(bytes.Repeat([]byte(name), 1000)); err != nil {
				t.Fatal(err)
			}
		}
		if err := fsys.SyncDir("/d"); err != nil {
			t.Fatal(err)
		}
		fsys.crash()
		switch got := fsys.dump(); {
		case run == 0:
			first = got
		case !reflect.DeepEqual(got, first):
			t.Fatalf("run %d of the same seed kept other bytes", run)
		}
	}
}

// Any sequence of saves, snapshots and compactions, with the power cut or the process
// killed at any point, Open itself included, and writes torn at random: the log reopens
// to exactly what was acknowledged, or, after a call that was cut short, to the state
// before it or after it; and what Open returns survives a later power cut.
func TestCrashKeepsWhatWasAcknowledged(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		fsys := newCrashFS()
		fsys.rnd = rand.New(rand.NewPCG(rapid.Uint64().Draw(rt, "seed"), 0))
		opt := Options{SegmentSize: int64(rapid.IntRange(100, 2000).Draw(rt, "segment"))}
		// A small frame limit, so that a base segment takes several frames and a crash
		// can tear it between them, as a large log's would; every Save here fits.
		defer func(old int) { maxFrame = old }(maxFrame)
		maxFrame = rapid.IntRange(400, 4000).Draw(rt, "frame limit")
		l, _ := open(rt, fsys, opt)
		var m model
		for step := range rapid.IntRange(1, 60).Draw(rt, "steps") {
			// The states the call may leave if it is cut short: before it, or after it.
			after := m
			var call func() error
			switch op := rapid.IntRange(0, 9).Draw(rt, "op"); {
			case op < 6: // save
				// Raft writes entries of the current term, which is at least the term of
				// every entry and snapshot before them.
				term := max(m.hs.Term, 1, m.term(m.last()))
				if rapid.IntRange(0, 4).Draw(rt, "new term") == 0 {
					term++
				}
				from := rapid.Uint64Range(max(m.hs.Commit, m.snap.Index)+1, m.last()+1).Draw(rt, "from")
				es := ents(term, from, from+uint64(rapid.IntRange(0, 4).Draw(rt, "n")))
				es = es[:len(es)-1]
				for _, e := range es {
					after = after.withEntry(e)
				}
				var hs HardState
				if rapid.Bool().Draw(rt, "hard state") {
					hs = after.hs
					if term > hs.Term {
						hs = HardState{Term: term, Commit: hs.Commit} // a new term, no vote yet
					}
					if rapid.Bool().Draw(rt, "vote") && hs.Vote == 0 {
						hs.Vote = 1
					}
					hs.Commit = rapid.Uint64Range(hs.Commit, after.last()).Draw(rt, "commit")
					after.hs = hs
				}
				call = func() error { return l.Save(hs, es) }
			case op < 8: // snapshot
				var s Snap
				switch kind := rapid.IntRange(0, 2).Draw(rt, "snapshot kind"); {
				case kind == 0 && m.hs.Commit > m.snap.Index: // the replica's own, of committed entries
					s.Index = rapid.Uint64Range(m.snap.Index+1, m.hs.Commit).Draw(rt, "snap")
					s.Term = m.term(s.Index)
				case kind == 1 && m.last() > max(m.hs.Commit, m.snap.Index): // a leader's, disagreeing with an uncommitted entry
					s.Index = rapid.Uint64Range(max(m.hs.Commit, m.snap.Index)+1, m.last()).Draw(rt, "snap")
					s.Term = max(m.hs.Term, m.term(m.last())) + 1
				default: // a leader's, past the log's end
					s.Index = m.last() + uint64(rapid.IntRange(1, 3).Draw(rt, "ahead"))
					s.Term = max(m.hs.Term, 1, m.term(m.last()))
				}
				data := fmt.Appendf(nil, "snapshot %d at step %d", s.Index, step)
				if s.Index <= after.last() && after.term(s.Index) == s.Term {
					after.es = append([]Entry(nil), after.es[s.Index-after.snap.Index:]...)
				} else {
					after.es = nil
				}
				after.snap, after.data = s, data
				after.hs.Commit = max(after.hs.Commit, s.Index)
				call = func() error { return l.SaveSnapshot(s, data) }
			default:
				call = l.Compact
			}
			may := []model{after}
			killed := false
			switch event := rapid.IntRange(0, 9).Draw(rt, "event"); {
			case event < 6: // the call returns; sometimes the power goes after
				if err := call(); err != nil {
					rt.Fatalf("step %d: %v", step, err)
				}
				m = after
				if event < 4 {
					continue
				}
				fsys.crash()
			default: // the power goes, or the process is killed, during the call
				fsys.calls = rapid.IntRange(1, 12).Draw(rt, "calls before the cut")
				if err := call(); err != nil {
					may = []model{m, after}
				} else {
					m = after // the call finished before the cut
				}
				if event < 8 {
					fsys.crash()
				} else {
					fsys.kill()
					killed = true
				}
			}
			closeLog(rt, l)
			// Open may be cut short too; then the power goes, and it runs again.
			if rapid.IntRange(0, 4).Draw(rt, "cut during Open") == 0 {
				fsys.calls = rapid.IntRange(1, 6).Draw(rt, "calls before the cut in Open")
				if l2, _, err := Open(fsys, dir, opt); err == nil {
					closeLog(rt, l2)
				}
				fsys.crash()
			}
			var st State
			l, st = reopen(rt, fsys, opt)
			found := false
			for _, a := range may {
				if sameState(st, a.state()) {
					m, found = a, true
					break
				}
			}
			if !found {
				rt.Fatalf("step %d: reopened to %+v\nwant one of %+v (files: %s)", step, st, may, fsys.files())
			}
			if killed {
				// What Open returned must be durable: a power cut now loses none of it.
				closeLog(rt, l)
				fsys.crash()
				var again State
				l, again = reopen(rt, fsys, opt)
				if !sameState(again, st) {
					rt.Fatalf("step %d: after a kill, Open returned %+v; after a power cut, %+v", step, st, again)
				}
			}
		}
	})
}

// After a sync fails, the bytes it did not write may still be read back from the page
// cache, and a later sync may report success without writing them. A reopen in the same
// boot must not return them as durable: a power cut later loses nothing Open returned.
func TestFailedSyncIsNotTrusted(t *testing.T) {
	for name, c := range map[string]struct {
		failSync int // which sync fails, counted from the failing Save's own
		want     []Entry
	}{
		"Save's sync":   {failSync: 1, want: ents(1, 1, 4)},
		"new segment's": {failSync: 2, want: ents(1, 1, 5)},
	} {
		t.Run(name, func(t *testing.T) {
			fsys := newCrashFS()
			l, _ := open(t, fsys, Options{SegmentSize: 200})
			for i := uint64(1); i <= 4; i++ {
				save(t, l, HardState{Term: 1, Vote: 1}, ents(1, i, i))
			}
			if l.size >= 200 || l.size+100 < 200 {
				t.Fatalf("the segment holds %d bytes; entry 5 must fill it past 200", l.size)
			}
			// Entry 5's Save fills the segment past 200 bytes, so a new segment starts
			// after its own sync.
			fsys.failSync = c.failSync
			if err := l.Save(HardState{Term: 1, Vote: 1}, ents(1, 5, 5)); err == nil || errors.Is(err, ErrUnsafe) {
				t.Fatalf("Save: %v; want the sync's error, and not ErrUnsafe, since the cut back works", err)
			}
			fsys.kill() // the replica stops and restarts, without a reboot
			l, st := reopen(t, fsys, Options{SegmentSize: 200})
			if !reflect.DeepEqual(st.Entries, c.want) {
				t.Fatalf("reopened to entries %+v, want %+v", st.Entries, c.want)
			}
			next := ents(1, uint64(len(c.want))+1, uint64(len(c.want))+1)
			save(t, l, HardState{}, next)
			closeLog(t, l)
			fsys.crash()
			_, after, err := Open(fsys, dir, Options{SegmentSize: 200})
			st.Entries = append(st.Entries, next...)
			if err != nil || !sameState(after, st) {
				t.Errorf("after a power cut: %+v, %v\nOpen had returned, and then saved, %+v", after, err, st)
			}
		})
	}
}

// A failed write that can't be cut back, or a failed new segment that can't be removed,
// leaves bytes a reopen in the same boot would trust: Save returns ErrUnsafe, and so
// does every later call, with a message that does not say to reopen.
func TestFailedCutBackIsUnsafe(t *testing.T) {
	for name, c := range map[string]struct {
		failSync     int // which sync fails, counted from the failing Save's own
		failTruncate int
		failRemove   int
	}{
		"Save's sync, and the cut back":       {failSync: 1, failTruncate: 1},
		"new segment's sync, and its removal": {failSync: 2, failRemove: 1},
	} {
		t.Run(name, func(t *testing.T) {
			fsys := newCrashFS()
			l, _ := open(t, fsys, Options{SegmentSize: 200})
			for i := uint64(1); i <= 4; i++ {
				save(t, l, HardState{Term: 1, Vote: 1}, ents(1, i, i))
			}
			if l.size >= 200 || l.size+100 < 200 {
				t.Fatalf("the segment holds %d bytes; entry 5 must fill it past 200", l.size)
			}
			fsys.failSync, fsys.failTruncate, fsys.failRemove = c.failSync, c.failTruncate, c.failRemove
			err := l.Save(HardState{Term: 1, Vote: 1}, ents(1, 5, 5))
			if !errors.Is(err, ErrUnsafe) {
				t.Fatalf("Save: %v, want ErrUnsafe", err)
			}
			if fsys.failTruncate != 0 || fsys.failRemove != 0 {
				t.Fatal("the cut back or the removal was never tried")
			}
			err = l.Save(HardState{Term: 1, Vote: 1}, ents(1, 6, 6))
			// The advice is in the words, so this one check reads them.
			if !errors.Is(err, ErrUnsafe) || !strings.Contains(err.Error(), "must not be reopened before the machine restarts") {
				t.Errorf("the next Save: %v, want ErrUnsafe, with the advice not to reopen", err)
			}
			_ = l.Close()
			if err := l.Save(HardState{}, nil); !errors.Is(err, ErrUnsafe) {
				t.Errorf("after Close: %v; Close must not replace ErrUnsafe", err)
			}
		})
	}
}

// Open locks the log's directory until Close: a second Open, with or without Create,
// fails with ErrInUse and changes nothing, even where the running log is in the middle
// of a write that a second Open would cut off as torn. A killed process holds no lock.
// (On the test disk; the real one is checked below.)
func TestLogIsLocked(t *testing.T) {
	fsys := newCrashFS()
	l, _ := open(t, fsys, Options{})
	save(t, l, HardState{Term: 1, Vote: 1}, ents(1, 1, 2))
	seg := fsys.live[dir+"/"+segName(1)]
	seg.data = append(seg.data, "half a frame"...) // a write the running log has begun
	before := fsys.dump()
	for _, create := range []bool{false, true} {
		if _, _, err := Open(fsys, dir, Options{Create: create}); !errors.Is(err, ErrInUse) {
			t.Errorf("a second Open (Create %v): %v, want ErrInUse", create, err)
		}
	}
	if !reflect.DeepEqual(fsys.dump(), before) {
		t.Error("a second Open changed the files of a running log")
	}
	seg.data = seg.data[:len(seg.data)-len("half a frame")]
	closeLog(t, l)
	old, _ := reopen(t, fsys, Options{}) // left open: the kill ends its process, and its lock
	fsys.kill()
	reopen(t, fsys, Options{})
	// The killed process's Log, closed late, must not release the new holder's lock.
	_ = old.Close()
	if _, _, err := Open(fsys, dir, Options{}); !errors.Is(err, ErrInUse) {
		t.Errorf("Open after a killed process's Log was closed: %v, want ErrInUse", err)
	}

	// A Log whose write failed still releases its lock at Close.
	fsys = newCrashFS()
	l, _ = open(t, fsys, Options{})
	fsys.failSync = 1
	if err := l.Save(HardState{Term: 1}, nil); err == nil {
		t.Fatal("the sync did not fail")
	}
	_ = l.Close()
	l, _ = reopen(t, fsys, Options{})
	closeLog(t, l)
}

// On disk, a second Open in the same process is refused too: the lock belongs to the
// open directory, not to the process, as a classic POSIX fcntl lock would. Close
// releases it.
func TestSecondOpenInTheSameProcessFails(t *testing.T) {
	d := t.TempDir()
	l, _, err := Open(OS{}, d, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(OS{}, d, Options{}); !errors.Is(err, ErrInUse) {
		t.Errorf("a second Open in the same process: %v, want ErrInUse", err)
	}
	closeLog(t, l)
	l, _, err = Open(OS{}, d, Options{})
	if err != nil {
		t.Fatalf("Open after Close: %v", err)
	}
	closeLog(t, l)
}

// holderEnv, when set to a directory, makes TestLockIsHeldByAnotherProcess the other
// process: it opens the log there, says so, and waits to be killed.
const holderEnv = "WAL_TEST_LOCK_HOLDER"

// A log open in another process can't be opened here, and once that process is killed,
// without closing anything, the kernel has released its lock.
func TestLockIsHeldByAnotherProcess(t *testing.T) {
	if d := os.Getenv(holderEnv); d != "" {
		if _, _, err := Open(OS{}, d, Options{}); err != nil {
			fmt.Println("holder:", err)
			os.Exit(1)
		}
		fmt.Println("locked")
		_, _ = io.Copy(io.Discard, os.Stdin) // until the parent kills it
		os.Exit(0)
	}
	d := t.TempDir()
	l, _, err := Open(OS{}, d, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	closeLog(t, l)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLockIsHeldByAnotherProcess$", "-test.count=1")
	cmd.Env = append(os.Environ(), holderEnv+"="+d)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "locked\n" {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("the other process: %q, %v", line, err)
	}
	if _, _, err := Open(OS{}, d, Options{}); !errors.Is(err, ErrInUse) {
		t.Errorf("Open while another process holds the log: %v, want ErrInUse", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait() // killed: its error is expected
	l, _, err = Open(OS{}, d, Options{})
	if err != nil {
		t.Fatalf("Open after the other process was killed: %v", err)
	}
	closeLog(t, l)
}

// A sync that fails in Open's repair can't be trusted either: Open returns ErrUnsafe,
// so that the replica does not reopen the log before the machine restarts.
func TestFailedSyncInOpenIsUnsafe(t *testing.T) {
	fsys := newCrashFS()
	l, _ := open(t, fsys, Options{})
	save(t, l, HardState{Term: 1, Vote: 1}, ents(1, 1, 2))
	// The write goes through, and the process is killed at the sync: its Save's error
	// stands for a process that returned nothing (see TestOpenMakesWhatItReadsDurable).
	fsys.calls = 2
	if err := l.Save(HardState{Term: 1, Vote: 1}, ents(1, 3, 3)); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("the cut Save: %v, want ErrUnsafe (its cut back fails too)", err)
	}
	fsys.kill()
	fsys.failSync = 1 // Open's sync of what the killed process left
	if _, _, err := Open(fsys, dir, Options{}); !errors.Is(err, ErrUnsafe) {
		t.Errorf("Open after its sync failed: %v, want ErrUnsafe", err)
	}
}

// A crash while a log is created leaves no log, or an empty one, never a damaged one:
// Open without Create then finds none or the empty one, and Open with Create makes it. A log whose only segment holds no
// valid frame is damage, refused with its snapshots kept.
func TestCreateIsAtomic(t *testing.T) {
	reached := map[string]bool{} // whether a run got its vote granted, per directory
	for calls := 1; calls <= 16; calls++ {
		for _, d := range []string{dir, "/var/lib/wal"} {
			// A kill, a power cut that keeps only what was synced, and power cuts that
			// keep some of the rest.
			for how := -2; how < 20; how++ {
				fsys := newCrashFS()
				if how >= 0 {
					fsys.rnd = rand.New(rand.NewPCG(uint64(how), uint64(calls)))
				}
				fsys.calls = calls
				l, _, err := Open(fsys, d, Options{Create: true})
				voted := false
				if err == nil {
					// A vote the replica grants once Save returns; the cut may come in Save.
					voted = l.Save(HardState{Term: 1, Vote: 1}, nil) == nil
					reached[d] = reached[d] || voted
					closeLog(t, l)
				}
				if how == -2 {
					fsys.kill()
				} else {
					fsys.crash()
				}
				l2, st, err2 := Open(fsys, d, Options{})
				if err2 == nil {
					closeLog(t, l2)
				}
				switch {
				case err == nil && (err2 != nil || voted && st.HardState.Vote != 1):
					t.Errorf("%s, cut at call %d (%d) after Open returned: %+v, %v; the log, and a granted vote, must survive", d, calls, how, st, err2)
				case err != nil && !errors.Is(err2, ErrNoLog) && (err2 != nil || !sameState(st, State{})):
					// Open was cut short: there is no log, or an empty one if the rename
					// landed; never a damaged one.
					t.Errorf("%s, cut at call %d (%d) of Open: %+v, %v; want no log or an empty one", d, calls, how, st, err2)
				}
				if err != nil {
					if _, _, err := Open(fsys, d, Options{Create: true}); err != nil {
						t.Errorf("%s, cut at call %d: creating again: %v", d, calls, err)
					}
				}
			}
		}
	}
	for _, d := range []string{dir, "/var/lib/wal"} {
		if !reached[d] {
			t.Errorf("%s: no run got its vote granted; the loop must go further", d)
		}
	}
	fsys := newCrashFS()
	l, _ := open(t, fsys, Options{})
	save(t, l, HardState{Term: 1, Commit: 3}, ents(1, 1, 3))
	if err := l.SaveSnapshot(Snap{Index: 2, Term: 1}, []byte("two")); err != nil {
		t.Fatal(err)
	}
	if err := l.Compact(); err != nil {
		t.Fatal(err)
	}
	closeLog(t, l)
	names, _ := fsys.ReadDir(dir)
	if len(names) != 2 || names[1] != segName(2) {
		t.Fatalf("after Compact: %v", names)
	}
	fsys.live[dir+"/"+segName(2)].data[frameHeader+3] ^= 1 // the base segment's only frame
	before := fsys.dump()
	if _, _, err := Open(fsys, dir, Options{Create: true}); !errors.Is(err, ErrCorrupt) || !errors.Is(err, errNoValidFrame) {
		t.Errorf("Open of a log whose only segment is damaged: %v", err)
	}
	if !reflect.DeepEqual(fsys.dump(), before) {
		t.Error("Open changed the files of a log it refused")
	}
}

// A frame is valid only at its own place: bytes inside a torn write that form a valid
// frame for another place (in a client's data, or in a stale block of a segment with
// another number) don't make the torn write look like damage. The first inner frame below sits at the very
// offset it was built for, so only its segment number can reject it.
func TestFrameIsBoundToItsPlace(t *testing.T) {
	for _, c := range []struct {
		name  string
		place func(at uint64) (uint64, uint64) // the segment and offset the inner frame is built for
	}{
		{"another segment, at this offset", func(at uint64) (uint64, uint64) { return 7, at }},
		{"this segment, at another offset", func(uint64) (uint64, uint64) { return 1, 0 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			fsys := newCrashFS()
			l, _ := open(t, fsys, Options{})
			save(t, l, HardState{Term: 1, Commit: 1}, ents(1, 1, 1))
			closeLog(t, l)
			seg := dir + "/" + segName(1)
			good, _ := fsys.ReadFile(seg)
			// The client's data holds the frame, after 40 bytes, inside the next Save's
			// frame: its header, the record's header, the entry's 20 bytes, then the data.
			at := uint64(len(good) + frameHeader + recHead + 20 + 40)
			var fb frameBuf
			fb.add(recState, encodeState(HardState{Term: 9}))
			inner := fb.frame(c.place(at))
			data := append(append(bytes.Repeat([]byte{'x'}, 40), inner...), bytes.Repeat([]byte{'y'}, 10)...)
			l, _ = reopen(t, fsys, Options{})
			save(t, l, HardState{}, []Entry{{Index: 2, Term: 1, Data: data}})
			closeLog(t, l)
			full, _ := fsys.ReadFile(seg)
			if !bytes.Equal(full[at:at+uint64(len(inner))], inner) {
				t.Fatal("the inner frame is not at the offset it was built for")
			}
			// The crash loses the Save's own header, or its last bytes after the inner
			// frame; the inner frame survives whole either way.
			for _, tear := range []string{"cut after the inner frame", "head zeroed"} {
				b := bytes.Clone(full)
				if tear == "head zeroed" {
					clear(b[len(good) : len(good)+frameHeader])
				} else {
					b = b[:len(b)-5]
				}
				_, st, err := Open(withFile(seg, b), dir, Options{})
				if err != nil || !reflect.DeepEqual(st.Entries, ents(1, 1, 1)) {
					t.Errorf("%s: %+v, %v; want the torn Save dropped", tear, st.Entries, err)
				}
			}
		})
	}
}

// Compact is atomic: a power cut or a kill at any call during it leaves the log as it
// was, also when the base segment takes several frames.
func TestCompactIsAtomic(t *testing.T) {
	defer func(old int) { maxFrame = old }(maxFrame)
	maxFrame = 300
	frames := 0 // the base segment's frames, after a Compact that finished
	// Up to the first count of calls at which Compact finishes before the cut.
	for calls := 1; frames == 0 && calls <= 200; calls++ {
		// A kill, a power cut keeping only what was synced, and power cuts keeping some
		// of the rest, directory changes included.
		for how := -2; how < 8; how++ {
			kill := how == -2
			fsys := newCrashFS()
			if how >= 0 {
				fsys.rnd = rand.New(rand.NewPCG(uint64(how), uint64(calls)))
			}
			l, _ := open(t, fsys, Options{SegmentSize: 200})
			for i := uint64(1); i <= 20; i++ {
				save(t, l, HardState{Term: 1, Commit: i - 1}, ents(1, i, i))
			}
			if err := l.SaveSnapshot(Snap{Index: 3, Term: 1}, []byte("three")); err != nil {
				t.Fatal(err)
			}
			closeLog(t, l)
			l, want := reopen(t, fsys, Options{SegmentSize: 200})
			fsys.calls = calls
			err := l.Compact()
			if err == nil && frames == 0 {
				b, _ := fsys.ReadFile(dir + "/" + segName(l.seq))
				for off := 0; off < len(b); frames++ {
					body, ok := frameAt(b, off, l.seq)
					if !ok {
						t.Fatalf("the base segment does not parse at %d", off)
					}
					off += frameHeader + len(body)
				}
			}
			if kill {
				fsys.kill()
			} else {
				fsys.crash()
			}
			if err == nil {
				closeLog(t, l)
			}
			_, st, err := Open(fsys, dir, Options{SegmentSize: 200})
			if err != nil || !sameState(st, want) {
				t.Errorf("cut at call %d of Compact (%d): %+v, %v\nwant %+v", calls, how, st, err, want)
			}
		}
	}
	if frames < 2 {
		t.Errorf("the base segment took %d frames; the test needs several", frames)
	}
}

// Hand-built records, for segments Save did not write.
type rec struct {
	typ     byte
	payload []byte
	raw     []byte // if set, the whole frame body, as it is: records that may not parse
}

func stateRec(term, vote, commit uint64) rec {
	return rec{typ: recState, payload: encodeState(HardState{Term: term, Vote: vote, Commit: commit})}
}
func entryRec(index, term uint64) rec {
	return rec{typ: recEntry, payload: encodeEntry(Entry{Index: index, Term: term})}
}
func snapRec(index, term uint64) rec {
	return rec{typ: recSnap, payload: encodeSnap(Snap{Index: index, Term: term})}
}
func headerRec(seq uint64, base bool) rec {
	return rec{typ: recHeader, payload: encodeHeader(header{seq: seq, base: base})}
}

// buildSegment builds segment seq with each record in a frame of its own, valid at its place.
func buildSegment(seq uint64, recs ...rec) []byte {
	var b []byte
	for _, r := range recs {
		var fb frameBuf
		if r.raw != nil {
			fb.Write(r.raw)
		} else {
			fb.add(r.typ, r.payload)
		}
		b = append(b, fb.frame(seq, uint64(len(b)))...)
	}
	return b
}

// A segment Save did not write must still be checked by Open: each segment below is
// built by hand with valid frames, and breaks one rule that Save or SaveSnapshot keeps.
// Replay checks record by record, so it does not check the order of the entries inside
// one frame; but any log it accepts is one a series of Saves of one entry each could
// have written.
func TestReplayRefusesWhatSaveRefuses(t *testing.T) {
	badFormat := encodeHeader(header{seq: 1, base: true})
	badFormat[0]++
	badBase := encodeHeader(header{seq: 1, base: true})
	badBase[12] = 2
	cases := map[string]struct {
		recs []rec
		want error
	}{
		"commit past the end":     {[]rec{headerRec(1, true), stateRec(1, 0, 5)}, errCommitPastEnd},
		"term goes back":          {[]rec{headerRec(1, true), stateRec(2, 0, 0), stateRec(1, 0, 0)}, errTermBack},
		"second vote":             {[]rec{headerRec(1, true), stateRec(1, 1, 0), stateRec(1, 2, 0)}, errSecondVote},
		"commit goes back":        {[]rec{headerRec(1, true), entryRec(1, 1), entryRec(2, 1), stateRec(1, 0, 2), stateRec(1, 0, 1)}, errCommitBack},
		"gap":                     {[]rec{headerRec(1, true), entryRec(1, 1), entryRec(3, 1)}, errGap},
		"term 0":                  {[]rec{headerRec(1, true), entryRec(1, 0)}, errTermZero},
		"entry term goes back":    {[]rec{headerRec(1, true), entryRec(1, 2), entryRec(2, 1)}, errEntryTermBack},
		"committed entry changed": {[]rec{headerRec(1, true), entryRec(1, 1), stateRec(1, 0, 1), entryRec(1, 2)}, errCommittedChanged},
		"entry in the snapshot":   {[]rec{headerRec(1, true), snapRec(2, 1), entryRec(2, 1)}, errInSnapshot},
		"snapshot goes back":      {[]rec{headerRec(1, true), snapRec(3, 1), snapRec(2, 1)}, errSnapBack},
		"short entry":             {[]rec{headerRec(1, true), {typ: recEntry, payload: make([]byte, 19)}}, errEntrySize},
		"snapshot record size":    {[]rec{headerRec(1, true), {typ: recSnap, payload: make([]byte, 15)}}, errSnapRecordSize},
		"base flag above 1":       {[]rec{{typ: recHeader, payload: badBase}}, errBaseFlag},
		"record header cut short": {[]rec{headerRec(1, true), {raw: []byte{recState, 24, 0}}}, errShortRecordHead},
		"record past its frame":   {[]rec{headerRec(1, true), {raw: []byte{recState, 100, 0, 0, 0, 1, 2}}}, errRecordPastFrame},
		// A frame of length 0 never passes frameAt, so it is damage, not a frame without
		// records (errEmptyFrame can't be reached from a segment).
		"frame of length 0":         {[]rec{headerRec(1, true), {raw: []byte{}}, stateRec(1, 0, 0)}, errFrameBeforeValid},
		"snapshot at index 0":       {[]rec{headerRec(1, true), snapRec(0, 1)}, errSnapZero},
		"snapshot of term 0":        {[]rec{headerRec(1, true), snapRec(1, 0)}, errSnapZero},
		"snapshot of another term":  {[]rec{headerRec(1, true), snapRec(2, 1), snapRec(2, 2)}, errSnapBack},
		"snapshot against a commit": {[]rec{headerRec(1, true), entryRec(1, 1), entryRec(2, 1), stateRec(1, 0, 2), snapRec(2, 2)}, errSnapAgainstCommit},
		"header of another segment": {[]rec{headerRec(2, true)}, errWrongSegment},
		"other format":              {[]rec{{typ: recHeader, payload: badFormat}}, errFormat},
		"no header":                 {[]rec{stateRec(1, 0, 0)}, errNotHeader},
		"oldest not a base":         {[]rec{headerRec(1, false)}, errNotBase},
		"unknown record":            {[]rec{headerRec(1, true), {typ: 99}}, errUnknownRecord},
		"bad hard state record":     {[]rec{headerRec(1, true), {typ: recState, payload: make([]byte, 23)}}, errStateSize},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fsys := withFile(dir+"/"+segName(1), buildSegment(1, c.recs...))
			_, _, err := Open(fsys, dir, Options{})
			if !errors.Is(err, ErrCorrupt) || !errors.Is(err, c.want) {
				t.Errorf("Open: %v, want ErrCorrupt and %v", err, c.want)
			}
		})
	}
	// The same builder makes a log Open accepts, so each case above fails on its rule.
	good := buildSegment(1, headerRec(1, true), entryRec(1, 1), entryRec(2, 1), stateRec(1, 1, 2), snapRec(1, 1), entryRec(3, 2), stateRec(2, 0, 2))
	fsys := withFile(dir+"/"+segName(1), good)
	fsys.live[dir+"/"+snapFile(Snap{Index: 1, Term: 1})] = &inode{data: snapshotBytes(nil)}
	if _, st, err := Open(fsys, dir, Options{}); err != nil || st.HardState != (HardState{Term: 2, Commit: 2}) || len(st.Entries) != 2 {
		t.Errorf("a good hand-built log: %+v, %v", st, err)
	}
}

// Logs of several hand-built segments: the rules hold across segments, a segment is
// read only as the one its name says, and a newer base segment replaces the older ones.
func TestHandBuiltSegments(t *testing.T) {
	type seg struct {
		seq  uint64
		recs []rec
	}
	logOf := func(segs ...seg) *crashFS {
		f := newCrashFS()
		f.dirs[dir], f.syncedDirs[dir] = true, true
		for _, s := range segs {
			b := buildSegment(s.seq, s.recs...)
			n := &inode{data: b, synced: len(b)}
			f.live[dir+"/"+segName(s.seq)], f.synced[dir+"/"+segName(s.seq)] = n, n
		}
		return f
	}
	first := seg{1, []rec{headerRec(1, true), entryRec(1, 1), entryRec(2, 1), stateRec(1, 1, 2)}}
	for name, c := range map[string]struct {
		segs []seg
		want error
	}{
		"a gap between segments":           {[]seg{first, {3, []rec{headerRec(3, false), entryRec(3, 1)}}}, errMissingSegment},
		"a header naming another":          {[]seg{first, {2, []rec{headerRec(1, false), entryRec(3, 1)}}}, errWrongSegment},
		"an empty segment before the last": {[]seg{first, {2, nil}, {3, []rec{headerRec(3, false)}}}, errEmptySegment},
		"term back across segments":        {[]seg{first, {2, []rec{headerRec(2, false), stateRec(0, 0, 2)}}}, errTermBack},
		"entry gap across segments":        {[]seg{first, {2, []rec{headerRec(2, false), entryRec(4, 1)}}}, errGap},
		"commit back across segments":      {[]seg{first, {2, []rec{headerRec(2, false), stateRec(1, 1, 1)}}}, errCommitBack},
	} {
		t.Run(name, func(t *testing.T) {
			f := logOf(c.segs...)
			before := f.dump()
			if _, _, err := Open(f, dir, Options{}); !errors.Is(err, ErrCorrupt) || !errors.Is(err, c.want) {
				t.Errorf("Open: %v, want ErrCorrupt and %v", err, c.want)
			}
			if !reflect.DeepEqual(f.dump(), before) {
				t.Error("Open changed the files of a log it refused")
			}
		})
	}
	// Good logs: two segments read as one, and a newer base segment that holds all that
	// is needed, so the older one is removed.
	f := logOf(first, seg{2, []rec{headerRec(2, false), entryRec(3, 2), stateRec(2, 0, 3)}})
	l, got, err := Open(f, dir, Options{})
	if err != nil || got.HardState != (HardState{Term: 2, Commit: 3}) || len(got.Entries) != 3 || got.Entries[2].Term != 2 {
		t.Fatalf("two good segments: %+v, %v", got, err)
	}
	closeLog(t, l)
	// The older segment ends with a commit index past its entries, which replay would
	// refuse: the log opens only if replay starts at the newer base.
	f = logOf(seg{1, []rec{headerRec(1, true), entryRec(1, 1), stateRec(1, 0, 9)}}, seg{2, []rec{headerRec(2, true), entryRec(1, 1), entryRec(2, 1), entryRec(3, 1), stateRec(1, 1, 3)}})
	l, got, err = Open(f, dir, Options{})
	if err != nil || got.HardState != (HardState{Term: 1, Vote: 1, Commit: 3}) || len(got.Entries) != 3 {
		t.Fatalf("a newer base segment: %+v, %v", got, err)
	}
	closeLog(t, l)
	if _, ok := f.live[dir+"/"+segName(1)]; ok {
		t.Error("the segment before the newer base was not removed")
	}
}

// Any bytes as a segment, and a snapshot at any position: Open refuses them, or returns
// a log that takes the next entry and reopens to the same state plus that entry.
func FuzzOpen(f *testing.F) {
	fsys := newCrashFS()
	l, _ := open(f, fsys, Options{})
	save(f, l, HardState{Term: 1, Vote: 1, Commit: 2}, ents(1, 1, 3))
	if err := l.SaveSnapshot(Snap{Index: 2, Term: 1}, []byte("fuzz")); err != nil {
		f.Fatal(err)
	}
	save(f, l, HardState{}, ents(1, 4, 4))
	b, _ := fsys.ReadFile(dir + "/" + segName(1))
	f.Add(b, uint64(2), uint64(1))
	f.Add(b[:len(b)-5], uint64(2), uint64(1))
	f.Add([]byte{}, uint64(0), uint64(0))
	f.Fuzz(func(t *testing.T, b []byte, index, term uint64) {
		fsys := withFile(dir+"/"+segName(1), b)
		if index > 0 && term > 0 {
			name := dir + "/" + snapFile(Snap{Index: index, Term: term})
			n := &inode{data: snapshotBytes([]byte("fuzz"))}
			n.synced = len(n.data)
			fsys.live[name], fsys.synced[name] = n, n
		}
		l, st, err := Open(fsys, dir, Options{})
		if err != nil {
			return
		}
		next := Entry{Index: st.Snap.Index + uint64(len(st.Entries)) + 1, Term: max(st.HardState.Term, 1, st.Snap.Term)}
		if len(st.Entries) > 0 {
			next.Term = max(next.Term, st.Entries[len(st.Entries)-1].Term)
		}
		if err := l.Save(HardState{}, []Entry{next}); err != nil {
			t.Fatalf("a log Open accepted refuses the next entry: %v (state %+v)", err, st)
		}
		closeLog(t, l)
		_, again, err := Open(fsys, dir, Options{})
		st.Entries = append(st.Entries, next)
		if err != nil || !sameState(again, st) {
			t.Fatalf("reopened: %+v, %v\nwant %+v", again, err, st)
		}
	})
}

// The real file system: a log cut short on disk reopens to what was before the cut.
func TestOSTornTail(t *testing.T) {
	d := t.TempDir()
	l, _, err := Open(OS{}, d, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	save(t, l, HardState{Term: 1}, ents(1, 1, 2))
	save(t, l, HardState{}, ents(1, 3, 3))
	closeLog(t, l)
	name := filepath.Join(d, segName(1))
	fi, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(name, fi.Size()-3); err != nil {
		t.Fatal(err)
	}
	l, st, err := Open(OS{}, d, Options{})
	if err != nil || !reflect.DeepEqual(st.Entries, ents(1, 1, 2)) {
		t.Fatalf("%+v, %v", st, err)
	}
	closeLog(t, l)
	// A directory in the log's directory is not passed over.
	if err := os.Mkdir(filepath.Join(d, "extra"), 0o750); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(OS{}, d, Options{}); !errors.Is(err, ErrCorrupt) || !errors.Is(err, errUnexpectedFile) {
		t.Errorf("Open with a directory inside: %v", err)
	}
}

// The two rule errors no other test reaches: a frame without records, which frameAt
// keeps from a segment (a frame of length 0 is damage), and a call after Close.
func TestFrameWithoutRecordsAndClosedLog(t *testing.T) {
	if _, err := records(nil); !errors.Is(err, errEmptyFrame) {
		t.Errorf("records of an empty body: %v, want errEmptyFrame", err)
	}
	l, _ := open(t, newCrashFS(), Options{})
	closeLog(t, l)
	if err := l.Save(HardState{Term: 1}, nil); !errors.Is(err, errClosed) || errors.Is(err, ErrCorrupt) || errors.Is(err, ErrUnsafe) {
		t.Errorf("Save after Close: %v, want errClosed alone", err)
	}
	if err := l.SaveSnapshot(Snap{Index: 1, Term: 1}, nil); !errors.Is(err, errClosed) || errors.Is(err, ErrCorrupt) || errors.Is(err, ErrUnsafe) {
		t.Errorf("SaveSnapshot after Close: %v, want errClosed alone", err)
	}
	if err := l.Compact(); !errors.Is(err, errClosed) || errors.Is(err, ErrCorrupt) || errors.Is(err, ErrUnsafe) {
		t.Errorf("Compact after Close: %v, want errClosed alone", err)
	}
}
