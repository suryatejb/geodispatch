package wal

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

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
			_, got, err := Open(fsys, d, Options{})
			if err != nil {
				t.Fatal(err)
			}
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

// A new leader's entries replace a tail that was not committed; a committed entry can
// only be written again unchanged.
func TestUncommittedTailIsReplaced(t *testing.T) {
	fsys := newCrashFS()
	l, _ := open(t, fsys, Options{})
	save(t, l, HardState{Term: 1, Commit: 2}, ents(1, 1, 5))
	save(t, l, HardState{Term: 2, Commit: 2}, nil)
	save(t, l, HardState{}, ents(2, 3, 4))
	if err := l.Save(HardState{}, ents(3, 2, 2)); err == nil {
		t.Error("a committed entry was changed")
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
		want     string
	}{
		"gap":                         {hs: HardState{}, es: ents(2, 7, 7), want: "gap"},
		"out of order":                {es: []Entry{ents(2, 6, 6)[0], ents(2, 8, 8)[0]}, want: "entry 8 after 6"},
		"out of order, after a match": {es: []Entry{ents(2, 5, 5)[0], ents(2, 4, 4)[0]}, want: "entry 4 after 5"},
		"term 0":                      {es: ents(0, 6, 6), want: "term 0"},
		"term goes back":              {es: ents(1, 6, 6), want: "after term"},
		"in the snapshot":             {es: ents(2, 2, 2), want: "in the snapshot"},
		"entry too big":               {es: []Entry{{Index: 6, Term: 2, Data: make([]byte, maxData+1)}}, want: "limit"},
		"save too big":                {es: ents(2, 6, 8), maxFrame: 100, want: "save fewer entries"},
		"hard term goes back":         {hs: HardState{Term: 1, Vote: 1, Commit: 4}, want: "term 1 after 2"},
		"second vote":                 {hs: HardState{Term: 2, Vote: 3, Commit: 4}, want: "vote for 3"},
		"commit goes back":            {hs: HardState{Term: 2, Vote: 1, Commit: 3}, want: "commit 3 after 4"},
		"commit past the end":         {hs: HardState{Term: 2, Vote: 1, Commit: 6}, want: "past the last entry"},
		"committed changed":           {es: ents(3, 4, 4), want: "committed"},
		"good entry, bad vote":        {hs: HardState{Term: 2, Vote: 3, Commit: 4}, es: ents(2, 6, 6), want: "vote for 3"},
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
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want an error with %q", err, c.want)
			}
			if after := fsys.dump(); !reflect.DeepEqual(after, before) {
				t.Errorf("a refused Save wrote: %s", fsys.files())
			}
			if c.maxFrame > 0 {
				maxFrame = 256 << 20
			}
			// Nothing of the refused Save is in memory, so entry 7 leaves a gap; entry 6 is
			// written, and the log reopens to the state before the refusal plus it.
			if err := l.Save(HardState{}, ents(2, 7, 7)); err == nil || !strings.Contains(err.Error(), "gap") {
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
	cases := map[string]struct {
		damage func(f *crashFS)
		want   string
	}{
		"byte flipped in an older segment": {func(f *crashFS) { f.live[segs(f)[0]].data[30] ^= 1 }, "not the last segment"},
		"older segment cut short": {func(f *crashFS) {
			n := f.live[segs(f)[0]]
			n.data = n.data[:len(n.data)-3]
		}, "not the last segment"},
		"older segment empty":      {func(f *crashFS) { f.live[segs(f)[1]].data = nil }, "is empty"},
		"byte flipped mid-segment": {func(f *crashFS) { lastSeg(f).data[frameHeader+2] ^= 1 }, "a valid one follows"},
		"frame length huge": {func(f *crashFS) {
			copy(lastSeg(f).data, []byte{0xff, 0xff, 0xff, 0xff})
		}, "a valid one follows"},
		"segment missing":  {func(f *crashFS) { delete(f.live, segs(f)[1]) }, "is missing"},
		"unknown file":     {func(f *crashFS) { f.live[dir+"/notes.txt"] = &inode{} }, "unexpected file"},
		"snapshot damaged": {func(f *crashFS) { f.live[snap].data[5] ^= 1 }, "fails its checksum"},
		"snapshot missing": {func(f *crashFS) { delete(f.live, snap) }, "the snapshot the log names"},
		"snapshots but no segment": {func(f *crashFS) {
			for _, s := range segs(f) {
				delete(f.live, s)
			}
		}, "snapshots but no segment"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := build()
			c.damage(f)
			before := f.dump()
			_, _, err := Open(f, dir, Options{SegmentSize: 200})
			if !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Open: %v, want ErrCorrupt saying %q", err, c.want)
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
		fsys.calls = 2 // the write goes through; the power fails at the sync
		if err := l.Save(HardState{Term: 1, Vote: 1, Commit: 2}, ents(1, 3, 3)); err == nil {
			t.Fatal("the cut did not come")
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
		// sync); the record is written; the power fails at its sync.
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
			if err := l.SaveSnapshot(Snap{Index: 2, Term: 5}, nil); err == nil {
				t.Error("a snapshot that disagrees with a committed entry was accepted")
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
			if err := l.SaveSnapshot(Snap{Index: s.Index - 1, Term: 2}, nil); err == nil {
				t.Error("a snapshot behind the last one was accepted")
			}
			if err := l.SaveSnapshot(Snap{Index: s.Index, Term: 3}, nil); err == nil {
				t.Error("a second snapshot at the same index, with another term, was accepted")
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
	_, st, err := Open(OS{}, d, Options{})
	if err != nil || !reflect.DeepEqual(st.Entries, ents(1, 1, 2)) {
		t.Fatalf("%+v, %v", st, err)
	}
	// A directory in the log's directory is not passed over.
	if err := os.Mkdir(filepath.Join(d, "extra"), 0o750); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(OS{}, d, Options{}); !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), "unexpected file extra") {
		t.Errorf("Open with a directory inside: %v", err)
	}
}
