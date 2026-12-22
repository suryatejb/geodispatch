package wal

import (
	"errors"
	"math/rand/v2"
	"reflect"
	"testing"
)

// SaveAll saves what one frame can't hold, in several Saves with the hard state in the
// last, and the log reads it all back.
func TestSaveAllSplitsWhatOneFrameCannotHold(t *testing.T) {
	opt := Options{MaxFrame: 300}
	es := ents(1, 1, 20)
	fsys := newCrashFS()
	l, _ := open(t, fsys, opt)
	hs := HardState{Term: 1, Vote: 1, Commit: 20}
	if err := l.Save(hs, es); !errors.Is(err, errSaveTooBig) {
		t.Fatalf("Save of 20 entries in one frame of at most 300 bytes: %v, want errSaveTooBig", err)
	}
	if err := l.SaveAll(hs, es); err != nil {
		t.Fatalf("SaveAll: %v", err)
	}
	b, err := fsys.ReadFile(dir + "/" + segName(l.seq))
	if err != nil {
		t.Fatal(err)
	}
	frames := 0
	for off := 0; off < len(b); frames++ {
		body, ok := frameAt(b, off, l.seq)
		if !ok {
			t.Fatalf("the segment does not parse at %d", off)
		}
		if len(body) > opt.MaxFrame {
			t.Fatalf("a frame of %d bytes; the limit is %d", len(body), opt.MaxFrame)
		}
		off += frameHeader + len(body)
	}
	if frames < 4 { // the header's frame, and at least three Saves
		t.Fatalf("%d frames; the test needs SaveAll to split", frames)
	}
	closeLog(t, l)
	_, st := reopen(t, fsys, opt)
	if want := (State{HardState: hs, Entries: es}); !sameState(st, want) {
		t.Fatalf("after SaveAll and a restart: %+v\nwant %+v", st, want)
	}
}

// A crash or a kill while SaveAll runs leaves the hard state from before with the first
// entries, or everything: never the new hard state without all its entries. The new
// hard state is a new term and vote, with a commit the first batch already holds, so
// that the log's own checks would not refuse it early.
func TestSaveAllCutShortLeavesAPrefix(t *testing.T) {
	opt := Options{MaxFrame: 300}
	es := ents(2, 1, 20)
	before, after := HardState{Term: 1, Vote: 1}, HardState{Term: 2, Vote: 2, Commit: 3}
	partial := 0
	for calls := 1; calls <= 40; calls++ {
		for how := -2; how < 4; how++ {
			fsys := newCrashFS()
			if how >= 0 {
				fsys.rnd = rand.New(rand.NewPCG(uint64(how), uint64(calls)))
			}
			l, _ := open(t, fsys, opt)
			save(t, l, before, nil)
			fsys.calls = calls
			err := l.SaveAll(after, es)
			if how == -2 {
				fsys.kill()
			} else {
				fsys.crash()
			}
			if err == nil {
				closeLog(t, l)
			}
			_, st, oerr := Open(fsys, dir, opt)
			if oerr != nil {
				t.Fatalf("cut at call %d (%d): Open: %v", calls, how, oerr)
			}
			k := len(st.Entries)
			switch {
			case k > len(es) || !reflect.DeepEqual(st.Entries, es[:k]) && k > 0:
				t.Fatalf("cut at call %d (%d): %d entries, not a prefix of the 20 saved", calls, how, k)
			case st.HardState == after && k != len(es):
				t.Fatalf("cut at call %d (%d): the new hard state with %d of the 20 entries", calls, how, k)
			case st.HardState != after && st.HardState != before:
				t.Fatalf("cut at call %d (%d): hard state %+v", calls, how, st.HardState)
			case st.HardState == before && k > 0 && k < len(es):
				partial++
			}
		}
	}
	if partial == 0 {
		t.Fatal("no cut left part of the entries; the test needs SaveAll to split")
	}
}

// A SaveAll the checks refuse changes nothing, though its first batches would pass,
// and the log takes the next call.
func TestSaveAllRefusesAsAWhole(t *testing.T) {
	opt := Options{MaxFrame: 300}
	gap := ents(1, 1, 20)
	gap[15].Index = 17 // entry 16 is missing, in the last batches
	for name, c := range map[string]struct {
		hs HardState
		es []Entry
	}{
		"a commit past the end":  {HardState{Term: 1, Vote: 1, Commit: 25}, ents(1, 1, 20)},
		"a gap in a later batch": {HardState{Term: 1, Vote: 1}, gap},
	} {
		t.Run(name, func(t *testing.T) {
			fsys := newCrashFS()
			l, _ := open(t, fsys, opt)
			save(t, l, HardState{Term: 1, Vote: 1}, ents(1, 1, 2))
			if err := l.SaveAll(c.hs, c.es); err == nil {
				t.Fatal("SaveAll accepted it")
			}
			save(t, l, HardState{Term: 1, Vote: 1, Commit: 3}, ents(1, 3, 3))
			closeLog(t, l)
			_, st := reopen(t, fsys, opt)
			if want := (State{HardState: HardState{Term: 1, Vote: 1, Commit: 3}, Entries: ents(1, 1, 3)}); !sameState(st, want) {
				t.Fatalf("after a refused SaveAll and a Save: %+v\nwant %+v", st, want)
			}
		})
	}
}

// SaveAll's batches fit the frame limit exactly: for each limit and entry size, a
// hard state included, no batch is refused as too big, and some fill the limit to the
// byte.
func TestSaveAllFitsTheLimitExactly(t *testing.T) {
	full := 0
	for limit := 200; limit <= 400; limit++ {
		for size := 0; size <= 40; size++ {
			opt := Options{MaxFrame: limit}
			fsys := newCrashFS()
			l, _ := open(t, fsys, opt)
			es := make([]Entry, 30)
			for i := range es {
				es[i] = Entry{Index: uint64(i + 1), Term: 1, Data: make([]byte, size)}
			}
			if err := l.SaveAll(HardState{Term: 1, Vote: 1, Commit: 30}, es); err != nil {
				t.Fatalf("limit %d, entries of %d bytes: %v", limit, size, err)
			}
			b, err := fsys.ReadFile(dir + "/" + segName(l.seq))
			if err != nil {
				t.Fatal(err)
			}
			for off := 0; off < len(b); {
				body, ok := frameAt(b, off, l.seq)
				if !ok {
					t.Fatalf("limit %d, size %d: the segment does not parse at %d", limit, size, off)
				}
				if len(body) == limit {
					full++
				}
				off += frameHeader + len(body)
			}
			closeLog(t, l)
		}
	}
	if full == 0 {
		t.Fatal("no batch filled the limit; the test does not reach the boundary")
	}
	t.Logf("%d frames filled the limit to the byte", full)
}
