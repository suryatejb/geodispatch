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
// entries, or everything: never the new hard state without all its entries.
func TestSaveAllCutShortLeavesAPrefix(t *testing.T) {
	opt := Options{MaxFrame: 300}
	es := ents(1, 1, 20)
	before, after := HardState{Term: 1, Vote: 1}, HardState{Term: 1, Vote: 1, Commit: 20}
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
