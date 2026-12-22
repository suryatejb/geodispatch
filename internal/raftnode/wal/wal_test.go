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

func open(t tb, fsys FS, opt Options) (*Log, State) {
	t.Helper()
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
				d = t.TempDir()
			}
			l, st, err := Open(fsys, d, Options{})
			if err != nil || !sameState(st, State{}) {
				t.Fatalf("a new log: %+v, %v", st, err)
			}
			save(t, l, HardState{Term: 1, Vote: 2}, ents(1, 1, 3))
			save(t, l, HardState{Term: 1, Vote: 2, Commit: 3}, ents(1, 4, 5))
			if err := l.SaveSnapshot(Snap{Index: 3, Term: 1}, []byte("state up to 3")); err != nil {
				t.Fatal(err)
			}
			save(t, l, HardState{}, ents(2, 6, 6))
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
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
	_, st := open(t, fsys, Options{})
	want := append(ents(1, 1, 2), ents(2, 3, 4)...)
	if !reflect.DeepEqual(st.Entries, want) {
		t.Errorf("entries %+v, want %+v", st.Entries, want)
	}
}

// Each refused Save names its reason and writes nothing.
func TestBadSavesAreRefused(t *testing.T) {
	cases := map[string]struct {
		hs   HardState
		es   []Entry
		want string
	}{
		"gap":                  {HardState{}, ents(2, 7, 7), "gap"},
		"out of order":         {HardState{}, []Entry{ents(2, 6, 6)[0], ents(2, 8, 8)[0]}, "after"},
		"term 0":               {HardState{}, ents(0, 6, 6), "term 0"},
		"term goes back":       {HardState{}, ents(1, 6, 6), "after term"},
		"in the snapshot":      {HardState{}, ents(2, 2, 2), "in the snapshot"},
		"entry too big":        {HardState{}, []Entry{{Index: 6, Term: 2, Data: make([]byte, maxData+1)}}, "limit"},
		"hard term goes back":  {HardState{Term: 1, Vote: 1, Commit: 4}, nil, "term 1 after 2"},
		"second vote":          {HardState{Term: 2, Vote: 3, Commit: 4}, nil, "vote for 3"},
		"commit goes back":     {HardState{Term: 2, Vote: 1, Commit: 3}, nil, "commit 3 after 4"},
		"commit past the end":  {HardState{Term: 2, Vote: 1, Commit: 6}, nil, "past the last entry"},
		"committed changed":    {HardState{}, ents(3, 4, 4), "committed"},
		"good entry, bad vote": {HardState{Term: 2, Vote: 3, Commit: 4}, ents(2, 6, 6), "vote for 3"},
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
			before := fsys.files()
			err := l.Save(c.hs, c.es)
			if err == nil || !bytes.Contains([]byte(err.Error()), []byte(c.want)) {
				t.Fatalf("got %v, want an error with %q", err, c.want)
			}
			if fsys.files() != before {
				t.Errorf("a refused Save wrote: %s, before %s", fsys.files(), before)
			}
			// What the log holds in memory still matches the disk: nothing of the refused
			// Save is in it, so entry 7 leaves a gap; entry 6 is written, and the log
			// reopens to the state before the refusal plus it.
			if err := l.Save(HardState{}, ents(2, 7, 7)); err == nil || !strings.Contains(err.Error(), "gap") {
				t.Errorf("entry 7 after the refusal: %v, want a gap", err)
			}
			save(t, l, HardState{}, ents(2, 6, 6))
			closeLog(t, l)
			_, st := open(t, fsys, Options{})
			want := State{HardState: HardState{Term: 2, Vote: 1, Commit: 4}, Snap: Snap{Index: 2, Term: 1},
				SnapData: []byte("s"), Entries: append(ents(1, 3, 3), ents(2, 4, 6)...)}
			if !sameState(st, want) {
				t.Errorf("after the refusal: %+v\nwant %+v", st, want)
			}
		})
	}
}

// A record cut short at the end of the log, wherever the cut falls, is dropped, and
// every record before it is kept; the log then takes new records.
func TestTornTailIsDropped(t *testing.T) {
	fsys := newCrashFS()
	l, _ := open(t, fsys, Options{})
	save(t, l, HardState{Term: 1, Commit: 1}, ents(1, 1, 2))
	closeLog(t, l)
	name := filepath.ToSlash(filepath.Join(dir, segName(1)))
	good, _ := fsys.ReadFile(name)
	l, _ = open(t, fsys, Options{})
	save(t, l, HardState{}, ents(1, 3, 3))
	closeLog(t, l)
	full, _ := fsys.ReadFile(name)
	for cut := len(good); cut < len(full); cut++ {
		for _, tail := range []string{"cut", "zeros", "flipped"} {
			f := newCrashFS()
			f.dirs[dir] = true
			b := bytes.Clone(full[:cut])
			switch tail {
			case "zeros":
				b = append(b, make([]byte, len(full)-cut)...)
			case "flipped":
				b = bytes.Clone(full)
				b[cut] ^= 0x40
				if cut < len(good)+4 {
					continue // a changed length is damage, not a torn write
				}
			}
			f.live[name] = &inode{data: b, synced: len(b)}
			f.synced[name] = f.live[name]
			l, st, err := Open(f, dir, Options{})
			if err != nil {
				t.Fatalf("%s at %d: %v", tail, cut, err)
			}
			if !reflect.DeepEqual(st.Entries, ents(1, 1, 2)) || st.HardState != (HardState{Term: 1, Commit: 1}) {
				t.Fatalf("%s at %d: %+v", tail, cut, st)
			}
			save(t, l, HardState{}, ents(1, 3, 3))
			closeLog(t, l)
			if _, st := open(t, f, Options{}); !reflect.DeepEqual(st.Entries, ents(1, 1, 3)) {
				t.Fatalf("%s at %d, after a new save: %+v", tail, cut, st.Entries)
			}
		}
	}
}

// Damage anywhere but a torn tail stops Open: dropping a record that was acknowledged
// could make a replica forget a vote or a committed entry.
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
		save(t, l, HardState{}, ents(1, 13, 13))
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
	if n := len(segs(build())); n < 3 {
		t.Fatalf("want at least 3 segments for this test, got %d", n)
	}
	// The error must say what is wrong, so that whoever repairs the replica knows.
	why := map[string]string{"segment missing": "is missing", "unknown file": "unexpected file", "snapshot missing": "the snapshot the log names"}
	cases := map[string]func(f *crashFS){
		"byte flipped in an older segment": func(f *crashFS) { f.live[segs(f)[0]].data[30] ^= 1 },
		"byte flipped mid-segment": func(f *crashFS) {
			s := segs(f)
			f.live[s[len(s)-1]].data[headerSize+2] ^= 1
		},
		"older segment cut short": func(f *crashFS) {
			n := f.live[segs(f)[0]]
			n.data = n.data[:len(n.data)-3]
		},
		"segment missing": func(f *crashFS) { delete(f.live, segs(f)[1]) },
		"unknown file":    func(f *crashFS) { f.live[dir+"/notes.txt"] = &inode{} },
		"snapshot damaged": func(f *crashFS) {
			f.live[dir+"/"+snapFile(Snap{Index: 4, Term: 1})].data[5] ^= 1
		},
		"snapshot missing": func(f *crashFS) { delete(f.live, dir+"/"+snapFile(Snap{Index: 4, Term: 1})) },
		"record length huge": func(f *crashFS) {
			s := segs(f)
			copy(f.live[s[len(s)-1]].data[21+8:], []byte{0xff, 0xff, 0xff, 0x7f})
		},
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			f := build()
			damage(f)
			_, _, err := Open(f, dir, Options{SegmentSize: 200})
			if !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), why[name]) {
				t.Errorf("Open: %v, want ErrCorrupt saying %q", err, why[name])
			}
		})
	}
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
	_, st := open(t, fsys, Options{SegmentSize: 150})
	want := State{HardState: HardState{Term: 1, Commit: 20}, Snap: Snap{Index: 15, Term: 1}, SnapData: []byte("up to 15"), Entries: ents(1, 16, 20)}
	if !sameState(st, want) {
		t.Errorf("after Compact and Open: %+v\nwant %+v", st, want)
	}
}

// A leader's snapshot past the log's end replaces the whole log.
func TestSnapshotPastTheEnd(t *testing.T) {
	fsys := newCrashFS()
	l, _ := open(t, fsys, Options{})
	save(t, l, HardState{Term: 1, Commit: 2}, ents(1, 1, 3))
	if err := l.SaveSnapshot(Snap{Index: 2, Term: 5}, nil); err == nil {
		t.Error("a snapshot that disagrees with a committed entry was accepted")
	}
	if err := l.SaveSnapshot(Snap{Index: 10, Term: 2}, []byte("leader's")); err != nil {
		t.Fatal(err)
	}
	save(t, l, HardState{Term: 2, Commit: 10}, ents(2, 11, 11))
	if err := l.SaveSnapshot(Snap{Index: 9, Term: 2}, nil); err == nil {
		t.Error("a snapshot behind the last one was accepted")
	}
	if err := l.SaveSnapshot(Snap{Index: 10, Term: 3}, nil); err == nil {
		t.Error("a second snapshot at the same index, with another term, was accepted")
	}
	closeLog(t, l)
	_, st := open(t, fsys, Options{})
	if st.Snap != (Snap{Index: 10, Term: 2}) || !reflect.DeepEqual(st.Entries, ents(2, 11, 11)) {
		t.Errorf("%+v", st)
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

// Any sequence of saves, snapshots and compactions, with a power cut at any point and
// writes torn at random: the log reopens to everything that was acknowledged, plus at
// most a prefix of the one call the cut interrupted.
func TestCrashKeepsWhatWasAcknowledged(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		fsys := newCrashFS()
		opt := Options{SegmentSize: int64(rapid.IntRange(100, 2000).Draw(rt, "segment"))}
		r := rand.New(rand.NewPCG(rapid.Uint64().Draw(rt, "seed"), 0))
		l, _ := open(rt, fsys, opt)
		var m model
		for step := range rapid.IntRange(1, 60).Draw(rt, "steps") {
			// What this call may leave if the power is cut during it: from the start
			// state, the call's records in order, up to all of them.
			var after []model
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
				if from <= m.last() && m.term(from) > term {
					from = m.last() + 1
				}
				if from > m.snap.Index+1 && m.term(from-1) > term {
					term = m.term(from - 1)
				}
				es := ents(term, from, from+uint64(rapid.IntRange(0, 4).Draw(rt, "n")))
				es = es[:len(es)-1]
				mid := m
				for _, e := range es {
					mid = mid.withEntry(e)
					after = append(after, mid)
				}
				var hs HardState
				if rapid.Bool().Draw(rt, "hard state") {
					hs = mid.hs
					if term > hs.Term {
						hs = HardState{Term: term, Commit: hs.Commit} // a new term, no vote yet
					}
					if rapid.Bool().Draw(rt, "vote") && hs.Vote == 0 {
						hs.Vote = 1
					}
					hs.Commit = rapid.Uint64Range(hs.Commit, mid.last()).Draw(rt, "commit")
					mid.hs = hs
					after = append(after, mid)
				}
				if len(after) == 0 {
					after = append(after, m) // nothing to save
				}
				call = func() error { return l.Save(hs, es) }
			case op < 8: // snapshot
				var s Snap
				if m.hs.Commit > m.snap.Index && rapid.IntRange(0, 4).Draw(rt, "leader's") > 0 {
					s.Index = rapid.Uint64Range(m.snap.Index+1, m.hs.Commit).Draw(rt, "snap")
					s.Term = m.term(s.Index)
				} else {
					s.Index = m.last() + uint64(rapid.IntRange(1, 3).Draw(rt, "ahead"))
					s.Term = max(m.hs.Term, 1)
					if m.last() > m.snap.Index {
						s.Term = max(s.Term, m.term(m.last()))
					}
				}
				data := fmt.Appendf(nil, "snapshot %d at step %d", s.Index, step)
				mid := m
				if s.Index <= mid.last() && mid.term(s.Index) == s.Term {
					mid.es = append([]Entry(nil), mid.es[s.Index-mid.snap.Index:]...)
				} else {
					mid.es = nil
				}
				mid.snap, mid.data = s, data
				after = append(after, mid)
				call = func() error { return l.SaveSnapshot(s, data) }
			default:
				after = append(after, m)
				call = l.Compact
			}
			// The states the log may reopen to: after an acknowledged call, only the state
			// after it; after a call the power cut interrupted, the state before it or
			// after any prefix of its records.
			var may []model
			if rapid.IntRange(0, 4).Draw(rt, "power cut") > 0 {
				if err := call(); err != nil {
					rt.Fatalf("step %d: %v", step, err)
				}
				m = after[len(after)-1]
				if rapid.IntRange(0, 5).Draw(rt, "crash") > 0 {
					continue
				}
				may = []model{m}
			} else {
				fsys.calls = rapid.IntRange(1, 12).Draw(rt, "calls before the cut")
				if err := call(); err == nil {
					may = after[len(after)-1:] // the call finished before the cut
				} else {
					may = append([]model{m}, after...)
				}
			}
			fsys.crash(r)
			closeLog(rt, l)
			var st State
			l, st = open(rt, fsys, opt)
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
		}
	})
}

// Any bytes as a segment: Open refuses them, or returns a log that takes a new entry and
// reopens to the same state plus that entry.
func FuzzOpen(f *testing.F) {
	fsys := newCrashFS()
	l, _ := open(f, fsys, Options{})
	save(f, l, HardState{Term: 1, Vote: 1, Commit: 2}, ents(1, 1, 3))
	b, _ := fsys.ReadFile(dir + "/" + segName(1))
	f.Add(b)
	f.Add(b[:len(b)-5])
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		fsys := newCrashFS()
		fsys.dirs[dir] = true
		n := &inode{data: bytes.Clone(b), synced: len(b)}
		fsys.live[dir+"/"+segName(1)], fsys.synced[dir+"/"+segName(1)] = n, n
		l, st, err := Open(fsys, dir, Options{})
		if err != nil {
			return
		}
		next := Entry{Index: st.Snap.Index + uint64(len(st.Entries)) + 1, Term: max(st.HardState.Term, 1)}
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
	l, _, err := Open(OS{}, d, Options{})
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
}
