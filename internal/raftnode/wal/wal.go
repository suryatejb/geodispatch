// Package wal is the write-ahead log of an assignment replica. It keeps the Raft log
// entries, the hard state (term, vote, commit) and the latest snapshot, and makes each
// change durable before the call returns, so that what a replica has acknowledged
// survives a crash.
//
// The log is a directory of segment files. Each holds records, each with its length and
// a CRC-32C checksum. Save appends records and syncs the file before it returns. A
// snapshot is written to its own file, synced and renamed into place before the log
// records it, so the log never names a snapshot that is not on disk. Compact starts a new
// base segment holding everything still needed, written under a temporary name and
// renamed once synced, then removes the older segments.
//
// After a crash, Open keeps every record that was synced. A record cut short at the very
// end of the last segment, which a crash during a write leaves, is removed: it was never
// acknowledged. Any other damage stops Open with an error, because dropping a record that
// was acknowledged could make a replica forget a vote or a committed entry.
//
// A Log is not safe for concurrent use.
package wal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"path"
	"strconv"
	"strings"
)

// Format is the version of the segment format.
const Format = 1

// Entry is a Raft log entry. Type is Raft's entry type, kept as a number.
type Entry struct {
	Index, Term uint64
	Type        uint32
	Data        []byte
}

// HardState is what Raft must remember across a restart: the current term, the vote in
// it, and the commit index.
type HardState struct {
	Term, Vote, Commit uint64
}

// Snap is the position of a snapshot: the index and term of the last entry it holds.
type Snap struct {
	Index, Term uint64
}

// State is what Open recovers.
type State struct {
	HardState HardState
	Snap      Snap
	SnapData  []byte  // the snapshot itself; nil if there is none
	Entries   []Entry // the entries after Snap.Index, in order
}

// ErrCorrupt is returned, wrapped, by Open when the log is damaged anywhere but a record
// cut short at its end.
var ErrCorrupt = errors.New("wal: log is damaged")

// Options are the log's settings.
type Options struct {
	// SegmentSize is the size after which Save starts a new segment. Default 64 MiB.
	SegmentSize int64
}

const (
	recHeader byte = 1 // first record of a segment
	recState  byte = 2
	recEntry  byte = 3
	recSnap   byte = 4

	headerSize = 8               // length and checksum of a record
	maxRecord  = 64<<20 + 1 + 20 // the largest record body: an entry of 64 MiB
	maxData    = 64 << 20        // the largest entry or snapshot accepted
	segSuffix  = ".wal"
	snapSuffix = ".snap"
	tmpSuffix  = ".tmp"
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// Log is an open write-ahead log.
type Log struct {
	fs      FS
	dir     string
	segSize int64

	f    File   // the last segment, open for appending
	seq  uint64 // its number
	size int64  // its size

	hs   HardState
	snap Snap
	ents []Entry // after snap.Index
	err  error   // set once a write fails: the log then refuses everything
}

// Open opens the log in dir, creating it if there is none, and returns what it holds.
func Open(fsys FS, dir string, opt Options) (*Log, State, error) {
	if opt.SegmentSize <= 0 {
		opt.SegmentSize = 64 << 20
	}
	l := &Log{fs: fsys, dir: path.Clean(dir), segSize: opt.SegmentSize}
	if err := fsys.MkdirAll(l.dir); err != nil {
		return nil, State{}, err
	}
	segs, snaps, err := l.list()
	if err != nil {
		return nil, State{}, err
	}
	if len(segs) == 0 {
		if err := l.startSegment(1, false); err != nil {
			return nil, State{}, err
		}
		return l, State{}, nil
	}
	if err := l.replay(segs); err != nil {
		return nil, State{}, err
	}
	st := State{HardState: l.hs, Snap: l.snap, Entries: cloneEntries(l.ents)}
	if l.snap.Index > 0 {
		data, err := l.readSnapshot(l.snap)
		if err != nil {
			return nil, State{}, err
		}
		st.SnapData = data
	}
	// Snapshots older than the one the log names are no longer needed. They are removed
	// only now, after the log naming the newer one has been read back.
	for _, s := range snaps {
		if s != l.snap {
			if err := fsys.Remove(l.snapName(s)); err != nil {
				return nil, State{}, err
			}
		}
	}
	return l, st, fsys.SyncDir(l.dir)
}

// list returns the segment numbers and snapshot positions in the directory, and removes
// temporary files a crash left behind.
func (l *Log) list() ([]uint64, []Snap, error) {
	names, err := l.fs.ReadDir(l.dir)
	if err != nil {
		return nil, nil, err
	}
	var segs []uint64
	var snaps []Snap
	removed := false
	for _, name := range names {
		switch {
		case strings.HasSuffix(name, tmpSuffix):
			if err := l.fs.Remove(path.Join(l.dir, name)); err != nil {
				return nil, nil, err
			}
			removed = true
		case strings.HasSuffix(name, segSuffix):
			seq, err := strconv.ParseUint(strings.TrimSuffix(name, segSuffix), 16, 64)
			if err != nil || name != segName(seq) {
				return nil, nil, fmt.Errorf("%w: unexpected file %s", ErrCorrupt, name)
			}
			segs = append(segs, seq)
		case strings.HasSuffix(name, snapSuffix):
			var s Snap
			if _, err := fmt.Sscanf(name, "%016x-%016x"+snapSuffix, &s.Term, &s.Index); err != nil || name != snapFile(s) {
				return nil, nil, fmt.Errorf("%w: unexpected file %s", ErrCorrupt, name)
			}
			snaps = append(snaps, s)
		default:
			return nil, nil, fmt.Errorf("%w: unexpected file %s", ErrCorrupt, name)
		}
	}
	if removed {
		if err := l.fs.SyncDir(l.dir); err != nil {
			return nil, nil, err
		}
	}
	return segs, snaps, nil
}

// replay reads the segments from the newest base segment on, and removes the older ones
// a crash during Compact left behind.
func (l *Log) replay(segs []uint64) error {
	type parsed struct {
		seq  uint64
		recs []record
		good int64 // bytes of whole, valid records
		torn bool  // the file has more bytes after them
	}
	var ps []parsed
	start := 0
	for i, seq := range segs {
		b, err := l.fs.ReadFile(path.Join(l.dir, segName(seq)))
		if err != nil {
			return err
		}
		recs, good, err := parse(b, i == len(segs)-1)
		if err != nil {
			return fmt.Errorf("%w: segment %s: %w", ErrCorrupt, segName(seq), err)
		}
		p := parsed{seq: seq, recs: recs, good: good, torn: good < int64(len(b))}
		if len(recs) == 0 {
			// Only the last segment can have no whole header: it was being created when
			// the replica crashed, and holds nothing that was acknowledged.
			if err := l.fs.Remove(path.Join(l.dir, segName(seq))); err != nil {
				return err
			}
			if err := l.fs.SyncDir(l.dir); err != nil {
				return err
			}
			continue
		}
		h, err := decodeHeader(recs[0])
		if err != nil || h.seq != seq {
			return fmt.Errorf("%w: segment %s has a bad header", ErrCorrupt, segName(seq))
		}
		if h.base {
			start = len(ps)
		}
		ps = append(ps, p)
	}
	if len(ps) == 0 {
		return l.startSegment(1, false)
	}
	if first, _ := decodeHeader(ps[start].recs[0]); !first.base {
		return fmt.Errorf("%w: segment %s is the oldest but not a base segment", ErrCorrupt, segName(ps[start].seq))
	}
	for i, p := range ps[start:] {
		if p.seq != ps[start].seq+uint64(i) {
			return fmt.Errorf("%w: segment %s is missing", ErrCorrupt, segName(ps[start].seq+uint64(i)))
		}
		for _, r := range p.recs[1:] {
			if err := l.apply(r); err != nil {
				return fmt.Errorf("%w: segment %s: %w", ErrCorrupt, segName(p.seq), err)
			}
		}
	}
	for _, p := range ps[:start] {
		if err := l.fs.Remove(path.Join(l.dir, segName(p.seq))); err != nil {
			return err
		}
	}
	last := ps[len(ps)-1]
	name := path.Join(l.dir, segName(last.seq))
	if last.torn {
		if err := l.fs.Truncate(name, last.good); err != nil {
			return err
		}
	}
	if err := l.fs.SyncDir(l.dir); err != nil {
		return err
	}
	f, err := l.fs.OpenAppend(name)
	if err != nil {
		return err
	}
	l.f, l.seq, l.size = f, last.seq, last.good
	return nil
}

// apply replays one record onto the log's state, with the checks Save makes.
func (l *Log) apply(r record) error {
	switch r.typ {
	case recState:
		hs, err := decodeState(r.body)
		if err != nil {
			return err
		}
		return l.setState(hs)
	case recEntry:
		e, err := decodeEntry(r.body)
		if err != nil {
			return err
		}
		return l.append([]Entry{e})
	case recSnap:
		s, err := decodeSnap(r.body)
		if err != nil {
			return err
		}
		return l.setSnap(s)
	default:
		return fmt.Errorf("record of type %d", r.typ)
	}
}

// Save makes the entries and the hard state durable, in that order, and returns once
// they are synced. A zero hard state means it is unchanged. An entry that matches the log
// (the same index, term and contents) is kept as it is; from the first that differs on,
// the entries replace the log's tail, as Raft does when a new leader's log differs. That
// tail must not be committed. If Save returns an error, the log refuses every later call:
// the replica must stop and reopen it.
func (l *Log) Save(hs HardState, ents []Entry) error {
	if l.err != nil {
		return l.err
	}
	if hs == (HardState{}) && len(ents) == 0 {
		return nil
	}
	// Check everything first, on copies, so a refused Save changes nothing.
	check := &Log{hs: l.hs, snap: l.snap, ents: l.ents[:len(l.ents):len(l.ents)]}
	if err := check.append(ents); err != nil {
		return err
	}
	if hs != (HardState{}) {
		if err := check.setState(hs); err != nil {
			return err
		}
	}
	var buf bytes.Buffer
	for _, e := range ents {
		writeRecord(&buf, recEntry, encodeEntry(e))
	}
	if hs != (HardState{}) {
		writeRecord(&buf, recState, encodeState(hs))
	}
	if err := l.write(buf.Bytes()); err != nil {
		return err
	}
	l.hs, l.ents = check.hs, check.ents
	if l.size >= l.segSize {
		return l.fail(l.startSegment(l.seq+1, false))
	}
	return nil
}

// SaveSnapshot makes a snapshot durable and records it in the log: the snapshot's file
// first, then the record. Entries up to its index are no longer needed after it; Compact
// removes them from disk.
func (l *Log) SaveSnapshot(s Snap, data []byte) error {
	if l.err != nil {
		return l.err
	}
	check := &Log{hs: l.hs, snap: l.snap, ents: l.ents}
	if err := check.setSnap(s); err != nil {
		return err
	}
	if len(data) > maxData {
		return fmt.Errorf("wal: snapshot of %d bytes; the limit is %d", len(data), maxData)
	}
	if err := l.writeFileAtomic(l.snapName(s), snapshotBytes(data)); err != nil {
		return l.fail(err)
	}
	var buf bytes.Buffer
	writeRecord(&buf, recSnap, encodeSnap(s))
	if err := l.write(buf.Bytes()); err != nil {
		return err
	}
	old := l.snap
	l.snap, l.ents = check.snap, check.ents
	// The older snapshot is not needed once the record of the newer one is durable.
	if old.Index > 0 && old != s {
		if err := l.fs.Remove(l.snapName(old)); err != nil {
			return l.fail(err)
		}
		return l.fail(l.fs.SyncDir(l.dir))
	}
	return nil
}

// Compact removes from disk the entries up to the latest snapshot, by starting a new base
// segment that holds the hard state, the snapshot's position and the entries after it.
func (l *Log) Compact() error {
	if l.err != nil {
		return l.err
	}
	old := l.seq
	if err := l.startSegment(l.seq+1, true); err != nil {
		return l.fail(err)
	}
	// The new base segment is durable under its name: the older ones are not needed.
	names, err := l.fs.ReadDir(l.dir)
	if err != nil {
		return l.fail(err)
	}
	for _, name := range names {
		if seq, err := strconv.ParseUint(strings.TrimSuffix(name, segSuffix), 16, 64); err == nil &&
			strings.HasSuffix(name, segSuffix) && seq <= old {
			if err := l.fs.Remove(path.Join(l.dir, name)); err != nil {
				return l.fail(err)
			}
		}
	}
	return l.fail(l.fs.SyncDir(l.dir))
}

// Close closes the log's file.
func (l *Log) Close() error {
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f, l.err = nil, errors.New("wal: log is closed")
	return err
}

// startSegment starts segment seq: its header, the hard state and the snapshot's position
// (and, for a base segment, the entries after it), synced. A base segment is written under
// a temporary name and renamed once synced, so that it is never seen half-written.
func (l *Log) startSegment(seq uint64, base bool) error {
	var buf bytes.Buffer
	// The order is the one replay needs: the snapshot, then the entries after it, then
	// the hard state, whose commit index may point into those entries.
	writeRecord(&buf, recHeader, encodeHeader(header{seq: seq, base: base || seq == 1}))
	if l.snap != (Snap{}) {
		writeRecord(&buf, recSnap, encodeSnap(l.snap))
	}
	if base {
		for _, e := range l.ents {
			writeRecord(&buf, recEntry, encodeEntry(e))
		}
	}
	if l.hs != (HardState{}) {
		writeRecord(&buf, recState, encodeState(l.hs))
	}
	name := path.Join(l.dir, segName(seq))
	if base {
		if err := l.writeFileAtomic(name, buf.Bytes()); err != nil {
			return err
		}
	} else {
		f, err := l.fs.Create(name)
		if err != nil {
			return err
		}
		if _, err := f.Write(buf.Bytes()); err != nil {
			return errors.Join(err, f.Close())
		}
		if err := f.Sync(); err != nil {
			return errors.Join(err, f.Close())
		}
		if err := f.Close(); err != nil {
			return err
		}
		if err := l.fs.SyncDir(l.dir); err != nil {
			return err
		}
	}
	f, err := l.fs.OpenAppend(name)
	if err != nil {
		return err
	}
	if l.f != nil {
		if err := l.f.Close(); err != nil {
			return errors.Join(err, f.Close())
		}
	}
	l.f, l.seq, l.size = f, seq, int64(buf.Len())
	return nil
}

// write appends to the last segment and syncs it. A failed write or sync leaves the
// file in an unknown state, so the log refuses everything after it.
func (l *Log) write(b []byte) error {
	if _, err := l.f.Write(b); err != nil {
		return l.fail(err)
	}
	if err := l.f.Sync(); err != nil {
		return l.fail(err)
	}
	l.size += int64(len(b))
	return nil
}

func (l *Log) fail(err error) error {
	if err != nil && l.err == nil {
		l.err = fmt.Errorf("wal: a write failed, so the log can't be trusted until it is reopened: %w", err)
	}
	return err
}

// writeFileAtomic writes a file under a temporary name, syncs it, renames it into place
// and syncs the directory.
func (l *Log) writeFileAtomic(name string, b []byte) error {
	tmp := name + tmpSuffix
	f, err := l.fs.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Sync(); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := l.fs.Rename(tmp, name); err != nil {
		return err
	}
	return l.fs.SyncDir(l.dir)
}

// setState checks a new hard state against the current one, and the log: the term never
// goes back, a vote once cast in a term never changes, and the commit index never goes
// back or past the log's end.
func (l *Log) setState(hs HardState) error {
	switch {
	case hs.Term < l.hs.Term:
		return fmt.Errorf("term %d after %d", hs.Term, l.hs.Term)
	case hs.Term == l.hs.Term && l.hs.Vote != 0 && hs.Vote != l.hs.Vote:
		return fmt.Errorf("vote for %d in term %d, after a vote for %d", hs.Vote, hs.Term, l.hs.Vote)
	case hs.Commit < l.hs.Commit:
		return fmt.Errorf("commit %d after %d", hs.Commit, l.hs.Commit)
	case hs.Commit > l.lastIndex():
		return fmt.Errorf("commit %d past the last entry %d", hs.Commit, l.lastIndex())
	}
	l.hs = hs
	return nil
}

// append adds entries, replacing any later ones from their first index on. Entries must
// follow on from the log, or from an earlier entry after the snapshot, with indexes in
// order and terms that never go back; an entry at or below the commit index may only be
// written again unchanged.
func (l *Log) append(ents []Entry) error {
	var before uint64 // the index of the entry before e in ents, or 0 for the first
	for _, e := range ents {
		switch {
		case len(e.Data) > maxData:
			return fmt.Errorf("entry %d has %d bytes; the limit is %d", e.Index, len(e.Data), maxData)
		case e.Term == 0:
			return fmt.Errorf("entry %d has term 0", e.Index)
		case before != 0 && e.Index != before+1:
			return fmt.Errorf("entry %d after %d", e.Index, before)
		case e.Index <= l.snap.Index:
			return fmt.Errorf("entry %d is in the snapshot, which ends at %d", e.Index, l.snap.Index)
		case e.Index > l.lastIndex()+1:
			return fmt.Errorf("entry %d leaves a gap after %d", e.Index, l.lastIndex())
		}
		prev := l.snap.Term
		if e.Index-1 > l.snap.Index {
			prev = l.ents[e.Index-1-l.snap.Index-1].Term
		}
		if e.Term < prev {
			return fmt.Errorf("entry %d has term %d, after term %d", e.Index, e.Term, prev)
		}
		if e.Index <= l.lastIndex() {
			old := l.ents[e.Index-l.snap.Index-1]
			if old.Term == e.Term && old.Type == e.Type && bytes.Equal(old.Data, e.Data) {
				continue // written again unchanged, as Compact or a retried Save does
			}
			if e.Index <= l.hs.Commit {
				return fmt.Errorf("entry %d would change, but it is committed (commit %d)", e.Index, l.hs.Commit)
			}
			k := e.Index - l.snap.Index - 1
			l.ents = l.ents[:k:k] // so the append below can't write into a slice shared with a copy
		}
		c := Entry{Index: e.Index, Term: e.Term, Type: e.Type}
		if len(e.Data) > 0 {
			c.Data = bytes.Clone(e.Data) // empty data is nil, as it is after Open
		}
		l.ents = append(l.ents, c)
		before = e.Index
	}
	return nil
}

// setSnap moves the snapshot forward and drops the entries it holds. A snapshot that
// agrees with the log keeps the entries after it; one past the log's end, or one whose
// term differs from the log's entry at its index, replaces the whole log, as installing
// a leader's snapshot does.
func (l *Log) setSnap(s Snap) error {
	switch {
	case s.Index == 0 || s.Term == 0:
		return fmt.Errorf("snapshot at index %d, term %d", s.Index, s.Term)
	case s.Index < l.snap.Index || (s.Index == l.snap.Index && s != l.snap):
		return fmt.Errorf("snapshot at %d after one at %d", s.Index, l.snap.Index)
	case s.Index <= l.hs.Commit && s.Index <= l.lastIndex() && l.termAt(s.Index) != s.Term:
		return fmt.Errorf("snapshot at %d has term %d; the committed entry there has %d", s.Index, s.Term, l.termAt(s.Index))
	}
	if s.Index <= l.lastIndex() && l.termAt(s.Index) == s.Term {
		l.ents = l.ents[s.Index-l.snap.Index:]
	} else {
		l.ents = nil
	}
	l.ents = l.ents[:len(l.ents):len(l.ents)]
	l.snap = s
	return nil
}

func (l *Log) lastIndex() uint64 { return l.snap.Index + uint64(len(l.ents)) }

// termAt is the term of the entry at i, which must be in [snap.Index, lastIndex].
func (l *Log) termAt(i uint64) uint64 {
	if i == l.snap.Index {
		return l.snap.Term
	}
	return l.ents[i-l.snap.Index-1].Term
}

func (l *Log) snapName(s Snap) string { return path.Join(l.dir, snapFile(s)) }

func (l *Log) readSnapshot(s Snap) ([]byte, error) {
	b, err := l.fs.ReadFile(l.snapName(s))
	if err != nil {
		return nil, fmt.Errorf("%w: the snapshot the log names: %w", ErrCorrupt, err)
	}
	if len(b) < 4 || crc32.Checksum(b[4:], castagnoli) != binary.LittleEndian.Uint32(b) {
		return nil, fmt.Errorf("%w: snapshot %s fails its checksum", ErrCorrupt, snapFile(s))
	}
	return b[4:], nil
}

func segName(seq uint64) string { return fmt.Sprintf("%016x", seq) + segSuffix }

func snapFile(s Snap) string { return fmt.Sprintf("%016x-%016x", s.Term, s.Index) + snapSuffix }

func snapshotBytes(data []byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, crc32.Checksum(data, castagnoli))
	return append(b, data...)
}

func cloneEntries(ents []Entry) []Entry {
	out := make([]Entry, len(ents))
	for i, e := range ents {
		out[i] = Entry{Index: e.Index, Term: e.Term, Type: e.Type, Data: bytes.Clone(e.Data)}
	}
	return out
}
