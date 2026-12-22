// Package wal is the write-ahead log of an assignment replica. It keeps the Raft log
// entries, the hard state (term, vote, commit) and the latest snapshot, and makes each
// change durable before the call returns, so that what a replica has acknowledged
// survives a crash.
//
// The log is a directory of segment files. Each write is one frame, holding records,
// with a header that holds its length and two CRC-32C checksums: one of the body, one
// that binds the frame to its segment and offset. Save writes one frame and syncs the file before it
// returns. A snapshot is written to its own file, synced and renamed into place before
// the log records it, so the log never names a snapshot that is not on disk. Compact
// starts a new base segment holding everything still needed, written under a temporary
// name and renamed once synced, then removes the older segments.
//
// After a crash, Open keeps every frame that was synced. A frame that fails at the end of
// the last segment, with no valid frame after it, is what a crash during a write leaves,
// and is removed, as a write that was never acknowledged. (Damage to that one frame
// looks the same, and would drop it although it was acknowledged: a CRC can't tell the
// two apart.) Any other damage stops Open with ErrCorrupt and changes no file, because
// dropping a write that was acknowledged could make a replica forget a vote or a
// committed entry.
//
// Open takes an exclusive lock on the log's directory, held until Close, so that no
// second Open, in this process or another, changes the files under a running log. A Log
// is not safe for concurrent use.
//
// The log needs a local file system on Linux: it relies on Linux's rules for syncing
// files and directories, and on flock(2), which network file systems emulate with other
// rules.
package wal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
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

// ErrCorrupt is returned, wrapped, by Open when the log is damaged in a way a crash can't
// explain.
var ErrCorrupt = errors.New("wal: log is damaged")

// ErrNoLog is returned, wrapped, by Open when there is no log and Options.Create is not
// set.
var ErrNoLog = errors.New("wal: there is no log")

// ErrUnsafe means a write or a sync failed and the log could not make sure that the
// bytes it failed on will not be read back: until the machine restarts, the log's files
// may show bytes the disk does not hold, which a reopen would read and return as
// durable. It is returned when a failed write or sync can't be cut back, when a failed
// new segment can't be removed, and when Open's own sync fails. The replica must not
// reopen the log before a restart of the machine (a restart of the process is not
// enough).
var ErrUnsafe = errors.New("wal: a write or sync failed; do not reopen the log before the machine restarts")

// ErrInUse is returned, wrapped, by Open when the log is already open, in this process
// or another.
var ErrInUse = errors.New("wal: the log is open elsewhere")

// Options are the log's settings.
type Options struct {
	// SegmentSize is the size after which Save starts a new segment. Default 64 MiB.
	SegmentSize int64
	// Create makes Open start a new log if there is none. Set it only when the replica
	// is new; a replica that has run before must find its log.
	Create bool
	// MaxFrame lowers the largest frame the log writes, 256 MiB, for tests of what
	// SaveAll splits. 0, or more than 256 MiB, means 256 MiB.
	MaxFrame int
}

const (
	recHeader byte = 1 // first record of a segment
	recState  byte = 2
	recEntry  byte = 3
	recSnap   byte = 4

	maxData    = 64 << 20 // the largest entry accepted; a snapshot, in its own file, has no limit
	segSuffix  = ".wal"
	snapSuffix = ".snap"
	tmpSuffix  = ".tmp"
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// Log is an open write-ahead log.
type Log struct {
	fs       FS
	dir      string
	segSize  int64
	maxFrame int       // Options.MaxFrame
	lock     io.Closer // the directory's lock, held from Open to Close

	f    File   // the last segment, open for appending
	seq  uint64 // its number
	size int64  // its size

	hs   HardState
	snap Snap
	ents []Entry // after snap.Index
	err  error   // set once a write fails: the log then refuses everything
}

// Open opens the log in dir and returns what it holds. If there is no log, Open creates
// one when opt.Create is set, and returns ErrNoLog otherwise: a replica that has run
// before must not start again from an empty log, which could make it vote twice in one
// term.
//
// Open reads and checks the whole log before it changes anything. Then it repairs what a
// crash may leave (a torn write at the end, a segment that was being created, files left
// by an interrupted snapshot or compaction) and syncs the last segment, so that what it
// returns is durable even if a killed process had left it only in the page cache.
//
// While a Log is open, another Open of its directory, in this process too, returns
// ErrInUse: close the Log before opening it again.
func Open(fsys FS, dir string, opt Options) (*Log, State, error) {
	if opt.SegmentSize <= 0 {
		opt.SegmentSize = 64 << 20
	}
	l := &Log{fs: fsys, dir: path.Clean(dir), segSize: opt.SegmentSize, maxFrame: opt.MaxFrame}
	// The lock comes first, so that nothing below reads or changes a log that is open
	// elsewhere. A missing directory holds no log; it is made only for a new one.
	lock, err := fsys.Lock(l.dir)
	if errors.Is(err, fs.ErrNotExist) {
		if !opt.Create {
			return nil, State{}, fmt.Errorf("%w in %s", ErrNoLog, l.dir)
		}
		if err := fsys.MkdirAll(l.dir); err != nil {
			return nil, State{}, err
		}
		lock, err = fsys.Lock(l.dir)
	}
	if err != nil {
		return nil, State{}, err
	}
	l.lock = lock
	st, err := l.open(opt.Create)
	if err != nil {
		return nil, State{}, errors.Join(err, l.Close())
	}
	return l, st, nil
}

// open is Open once the directory is locked.
func (l *Log) open(create bool) (State, error) {
	names, err := l.fs.ReadDir(l.dir)
	if err != nil {
		return State{}, err
	}
	segs, snaps, tmps, err := classify(names)
	if err != nil {
		return State{}, err
	}
	if len(segs) == 0 {
		switch {
		case len(snaps) > 0:
			return State{}, fmt.Errorf("%w: %w", ErrCorrupt, errSnapsWithoutSegment)
		case !create:
			return State{}, fmt.Errorf("%w in %s", ErrNoLog, l.dir)
		}
		return State{}, l.create(tmps)
	}
	fix, err := l.replay(segs)
	if err != nil {
		return State{}, err
	}
	st := State{HardState: l.hs, Snap: l.snap, Entries: cloneEntries(l.ents)}
	if l.snap.Index > 0 {
		if st.SnapData, err = l.readSnapshot(l.snap); err != nil {
			return State{}, err
		}
	}
	return st, l.repair(fix, tmps, snaps)
}

// classify sorts a directory's names into segment numbers, snapshot positions and
// temporary files; any other name is damage.
func classify(names []string) (segs []uint64, snaps []Snap, tmps []string, err error) {
	for _, name := range names {
		switch {
		case strings.HasSuffix(name, tmpSuffix):
			// Only the log's own: a segment's or a snapshot's name, then the suffix.
			if _, _, _, err := classify([]string{strings.TrimSuffix(name, tmpSuffix)}); err != nil || strings.Count(name, tmpSuffix) > 1 {
				return nil, nil, nil, fmt.Errorf("%w: %w: %s", ErrCorrupt, errUnexpectedFile, name)
			}
			tmps = append(tmps, name)
		case strings.HasSuffix(name, segSuffix):
			seq, err := strconv.ParseUint(strings.TrimSuffix(name, segSuffix), 16, 64)
			if err != nil || name != segName(seq) {
				return nil, nil, nil, fmt.Errorf("%w: %w: %s", ErrCorrupt, errUnexpectedFile, name)
			}
			segs = append(segs, seq)
		case strings.HasSuffix(name, snapSuffix):
			var s Snap
			if _, err := fmt.Sscanf(name, "%016x-%016x"+snapSuffix, &s.Term, &s.Index); err != nil || name != snapFile(s) {
				return nil, nil, nil, fmt.Errorf("%w: %w: %s", ErrCorrupt, errUnexpectedFile, name)
			}
			snaps = append(snaps, s)
		default:
			return nil, nil, nil, fmt.Errorf("%w: %w: %s", ErrCorrupt, errUnexpectedFile, name)
		}
	}
	return segs, snaps, tmps, nil
}

// create starts a new log: the directory, synced in every directory above it, and the
// first segment.
func (l *Log) create(tmps []string) error {
	if err := l.fs.MkdirAll(l.dir); err != nil {
		return err
	}
	for _, name := range tmps {
		if err := l.fs.Remove(path.Join(l.dir, name)); err != nil {
			return err
		}
	}
	// MkdirAll may have made several directories: each is durable only once the one
	// above it is synced.
	for d := l.dir; path.Dir(d) != d; d = path.Dir(d) {
		if err := l.fs.SyncDir(path.Dir(d)); err != nil {
			return err
		}
	}
	return l.startSegment(1, false)
}

// fix is what Open must repair once the log has been read and checked.
type fix struct {
	remove []uint64 // segments: older than the newest base, or the last, if it never got a header
	last   uint64   // the last segment with records
	good   int64    // where its valid frames end
	torn   bool     // it has bytes after them: a torn write
}

// replay reads and checks the segments, from the newest base segment on, into the log's
// state, and says what must be repaired. It changes nothing on disk.
func (l *Log) replay(segs []uint64) (fix, error) {
	type parsed struct {
		seq  uint64
		recs []record
		good int64
		torn bool
	}
	var ps []parsed
	var f fix
	start := 0
	for i, seq := range segs {
		b, err := l.fs.ReadFile(path.Join(l.dir, segName(seq)))
		if err != nil {
			return fix{}, err
		}
		last := i == len(segs)-1
		recs, good, err := parse(b, seq, last)
		if err != nil {
			return fix{}, fmt.Errorf("%w: segment %s: %w", ErrCorrupt, segName(seq), err)
		}
		if len(recs) == 0 {
			if !last {
				return fix{}, fmt.Errorf("%w: %w: %s", ErrCorrupt, errEmptySegment, segName(seq))
			}
			// The last segment was being created when the replica crashed. It holds
			// nothing that was acknowledged.
			f.remove = append(f.remove, seq)
			continue
		}
		h, err := decodeHeader(recs[0])
		if err == nil && h.seq != seq {
			err = fmt.Errorf("%w: segment %s", errWrongSegment, segName(h.seq))
		}
		if err != nil {
			return fix{}, fmt.Errorf("%w: segment %s has a bad header: %w", ErrCorrupt, segName(seq), err)
		}
		if h.base {
			start = len(ps)
		}
		ps = append(ps, parsed{seq: seq, recs: recs, good: good, torn: good < int64(len(b))})
	}
	if len(ps) == 0 {
		// A crash can't leave this: the first segment and every base segment are written
		// atomically, and a later one is created only while they exist.
		return fix{}, fmt.Errorf("%w: %w", ErrCorrupt, errNoValidFrame)
	}
	if first, _ := decodeHeader(ps[start].recs[0]); !first.base {
		return fix{}, fmt.Errorf("%w: %w: %s", ErrCorrupt, errNotBase, segName(ps[start].seq))
	}
	for i, p := range ps[start:] {
		if p.seq != ps[start].seq+uint64(i) {
			return fix{}, fmt.Errorf("%w: %w: %s", ErrCorrupt, errMissingSegment, segName(ps[start].seq+uint64(i)))
		}
		for _, r := range p.recs[1:] {
			if err := l.apply(r); err != nil {
				return fix{}, fmt.Errorf("%w: segment %s: %w", ErrCorrupt, segName(p.seq), err)
			}
		}
	}
	for _, p := range ps[:start] {
		f.remove = append(f.remove, p.seq) // left by a compaction a crash interrupted
	}
	last := ps[len(ps)-1]
	f.last, f.good, f.torn = last.seq, last.good, last.torn
	return f, nil
}

// repair makes the changes replay found were needed, opens the last segment for
// appending and syncs it, then removes the files the log no longer needs.
func (l *Log) repair(f fix, tmps []string, snaps []Snap) error {
	for _, name := range tmps {
		if err := l.fs.Remove(path.Join(l.dir, name)); err != nil {
			return err
		}
	}
	for _, seq := range f.remove {
		if err := l.fs.Remove(path.Join(l.dir, segName(seq))); err != nil {
			return err
		}
	}
	if f.torn {
		if err := l.fs.Truncate(path.Join(l.dir, segName(f.last)), f.good); err != nil {
			return err
		}
	}
	if err := l.fs.SyncDir(l.dir); err != nil {
		return err
	}
	file, err := l.fs.OpenAppend(path.Join(l.dir, segName(f.last)))
	if err != nil {
		return err
	}
	l.f, l.seq, l.size = file, f.last, f.good
	// What Open read may have been only in the page cache, written by a process that
	// was killed before it synced. Raft will treat it as durable, so it must be. If the
	// sync fails, a later one may report success without writing those bytes.
	if err := l.f.Sync(); err != nil {
		return fmt.Errorf("%w: %w", ErrUnsafe, err)
	}
	// Snapshots older than the one the log names are no longer needed, and a newer one
	// it does not name was never recorded. They go only now that the log is synced.
	for _, s := range snaps {
		if s != l.snap {
			if err := l.fs.Remove(l.snapName(s)); err != nil {
				return err
			}
		}
	}
	return l.fs.SyncDir(l.dir)
}

// apply replays one record onto the log's state, with the checks Save makes.
func (l *Log) apply(r record) error {
	switch r.typ {
	case recState:
		hs, err := decodeState(r.body)
		if err != nil {
			return err
		}
		if err := l.checkState(hs, l.lastIndex()); err != nil {
			return err
		}
		l.hs = hs
		return nil
	case recEntry:
		e, err := decodeEntry(r.body)
		if err != nil {
			return err
		}
		p, err := l.plan([]Entry{e})
		if err != nil {
			return err
		}
		l.ents = append(l.ents[:p.keep], p.add...)
		return nil
	case recSnap:
		s, err := decodeSnap(r.body)
		if err != nil {
			return err
		}
		return l.setSnap(s)
	default:
		return fmt.Errorf("%w: %d", errUnknownRecord, r.typ)
	}
}

// MaxEntryData is the most data an entry may hold: Save refuses a larger one.
const MaxEntryData = maxData

// frameLimit is the largest frame the log writes.
func (l *Log) frameLimit() int {
	if l.maxFrame > 0 && l.maxFrame < maxFrame {
		return l.maxFrame
	}
	return maxFrame
}

// SaveAll saves hs and ents as Save does, in as many Saves as the frame limit needs,
// with the hard state in the last. Each Save is synced before the next, so a crash
// between two leaves the first entries without the hard state that came with them: a
// log Raft accepts, as entries received but not yet acknowledged.
//
// The checks run on everything first, an entry too big for a frame with room for a hard
// state included, so a SaveAll they refuse changes nothing, as a refused Save does. After them, a later Save
// can fail only to write; the ones before it then stay saved, and the log refuses every
// call after it, as after any failed write.
func (l *Log) SaveAll(hs HardState, ents []Entry) error {
	if l.err != nil {
		return l.err
	}
	p, err := l.plan(ents)
	if err != nil {
		return err
	}
	if hs != (HardState{}) {
		if err := l.checkState(hs, p.last(l.snap.Index)); err != nil {
			return err
		}
	}
	limit := l.frameLimit()
	room := recHead + len(encodeState(hs))
	for _, e := range ents {
		if size := recHead + entryHead + len(e.Data) + room; size > limit {
			return fmt.Errorf("%w: entry %d needs a frame of %d bytes; the limit is %d", errSaveTooBig, e.Index, size, limit)
		}
	}
	for {
		// Room for the hard state is kept in every batch, though only the last holds it:
		// a few bytes, and one rule for every batch.
		n, size := 0, room
		for n < len(ents) {
			next := recHead + entryHead + len(ents[n].Data)
			if n > 0 && size+next > limit {
				break
			}
			size += next
			n++
		}
		if n == len(ents) {
			return l.Save(hs, ents)
		}
		if err := l.Save(HardState{}, ents[:n]); err != nil {
			return err
		}
		ents = ents[n:]
	}
}

// Save makes the entries and the hard state durable, in that order, and returns once
// they are synced. A zero hard state means it is unchanged. An entry that matches the log
// (the same index, term and contents) is kept as it is; from the first that differs on,
// the entries replace the log's tail, as Raft does when a new leader's log differs. That
// tail must not be committed. A Save the checks refuse changes nothing, and the log takes
// later calls. If a write or sync fails, the log refuses every later call: the replica
// must stop, and reopen it only if the error is not ErrUnsafe.
func (l *Log) Save(hs HardState, ents []Entry) error {
	if l.err != nil {
		return l.err
	}
	if hs == (HardState{}) && len(ents) == 0 {
		return nil
	}
	// Check everything first, without changing anything, so a refused Save changes
	// nothing; the checks cost time in the entries saved, not in the log's length.
	p, err := l.plan(ents)
	if err != nil {
		return err
	}
	if hs != (HardState{}) {
		if err := l.checkState(hs, p.last(l.snap.Index)); err != nil {
			return err
		}
	}
	// One write, one frame: a crash leaves all of it or a torn frame Open drops.
	var fb frameBuf
	for _, e := range ents {
		fb.add(recEntry, encodeEntry(e))
	}
	if hs != (HardState{}) {
		fb.add(recState, encodeState(hs))
	}
	if fb.Len() > l.frameLimit() {
		return fmt.Errorf("%w: %d bytes; the limit is %d, so save fewer entries at once (SaveAll splits them)", errSaveTooBig, fb.Len(), l.frameLimit())
	}
	if err := l.write(fb.frame(l.seq, uint64(l.size))); err != nil { //nolint:gosec // G115: a size is never negative
		return err
	}
	l.ents = append(l.ents[:p.keep], p.add...)
	if hs != (HardState{}) {
		l.hs = hs
	}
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
	if err := l.writeFileAtomic(l.snapName(s), snapshotBytes(data)); err != nil {
		return l.fail(err)
	}
	var fb frameBuf
	fb.add(recSnap, encodeSnap(s))
	if err := l.write(fb.frame(l.seq, uint64(l.size))); err != nil { //nolint:gosec // G115: a size is never negative
		return err
	}
	old := l.snap
	l.hs, l.snap, l.ents = check.hs, check.snap, check.ents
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

// Close closes the log's file and releases the directory's lock.
func (l *Log) Close() error {
	if l.f == nil && l.lock == nil {
		return nil
	}
	var err error
	if l.f != nil {
		err = l.f.Close()
	}
	if l.lock != nil {
		err = errors.Join(err, l.lock.Close())
	}
	l.f, l.lock = nil, nil
	if l.err == nil { // an earlier failure, ErrUnsafe above all, stays the answer
		l.err = errClosed
	}
	return err
}

// startSegment starts segment seq: its header, the hard state and the snapshot's position
// (and, for a base segment, the entries after it), synced. A base segment is written under
// a temporary name and renamed once synced, so that it is never seen half-written.
func (l *Log) startSegment(seq uint64, base bool) error {
	// The order is the one replay needs: the snapshot, then the entries after it, then
	// the hard state, whose commit index may point into those entries. A base segment
	// may need several frames; it is renamed into place only once all are synced.
	var buf []byte
	var fb frameBuf
	add := func(typ byte, payload []byte) {
		if fb.Len() > 0 && fb.Len()+recHead+len(payload) > l.frameLimit() {
			buf = append(buf, fb.frame(seq, uint64(len(buf)))...)
			fb.Reset()
		}
		fb.add(typ, payload)
	}
	// The first segment is a base segment, written atomically like the others, so that a
	// crash while a log is created leaves no segment, not a torn one.
	h := header{seq: seq, base: base || seq == 1}
	add(recHeader, encodeHeader(h))
	if l.snap != (Snap{}) {
		add(recSnap, encodeSnap(l.snap))
	}
	if base {
		for _, e := range l.ents {
			add(recEntry, encodeEntry(e))
		}
	}
	if l.hs != (HardState{}) {
		add(recState, encodeState(l.hs))
	}
	buf = append(buf, fb.frame(seq, uint64(len(buf)))...)
	name := path.Join(l.dir, segName(seq))
	if h.base {
		if err := l.writeFileAtomic(name, buf); err != nil {
			return err
		}
	} else {
		f, err := l.fs.Create(name)
		if err != nil {
			return err
		}
		_, err = f.Write(buf)
		if err == nil {
			err = f.Sync()
		}
		if err != nil {
			// As in write: the segment must not be found by a reopen in the same boot,
			// with bytes that may never reach the disk. It is closed first, as some
			// systems can't remove an open file.
			err = errors.Join(err, f.Close())
			if rerr := l.fs.Remove(name); rerr != nil {
				return fmt.Errorf("%w: %w", ErrUnsafe, errors.Join(err, rerr))
			}
			return err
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
	l.f, l.seq, l.size = f, seq, int64(len(buf))
	return nil
}

// write appends to the last segment and syncs it. A failed write or sync leaves the
// file in an unknown state, so the log refuses everything after it.
func (l *Log) write(b []byte) error {
	_, err := l.f.Write(b)
	if err == nil {
		err = l.f.Sync()
	}
	if err != nil {
		// After a failed write or sync, Linux may keep the bytes in its page cache marked
		// as written, so a reopen in the same boot would read them, sync them "successfully"
		// and return them as durable. Cutting them off (Truncate syncs) means it can't.
		// If the cut fails too, the error is ErrUnsafe.
		if cerr := l.fs.Truncate(path.Join(l.dir, segName(l.seq)), l.size); cerr != nil {
			return l.fail(fmt.Errorf("%w: %w", ErrUnsafe, errors.Join(err, cerr)))
		}
		return l.fail(err)
	}
	l.size += int64(len(b))
	return nil
}

func (l *Log) fail(err error) error {
	switch {
	case err == nil || l.err != nil:
	case errors.Is(err, ErrUnsafe):
		l.err = fmt.Errorf("wal: a write failed, and the log must not be reopened before the machine restarts: %w", err)
	default:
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

// checkState checks a new hard state against the current one, and the log's last index
// once the entries saved with it are in: the term never goes back, a vote once cast in a
// term never changes, and the commit index never goes back or past the log's end.
func (l *Log) checkState(hs HardState, last uint64) error {
	switch {
	case hs.Term < l.hs.Term:
		return fmt.Errorf("%w: term %d after %d", errTermBack, hs.Term, l.hs.Term)
	case hs.Term == l.hs.Term && l.hs.Vote != 0 && hs.Vote != l.hs.Vote:
		return fmt.Errorf("%w: a vote for %d in term %d, after a vote for %d", errSecondVote, hs.Vote, hs.Term, l.hs.Vote)
	case hs.Commit < l.hs.Commit:
		return fmt.Errorf("%w: commit %d after %d", errCommitBack, hs.Commit, l.hs.Commit)
	case hs.Commit > last:
		return fmt.Errorf("%w: commit %d, last entry %d", errCommitPastEnd, hs.Commit, last)
	}
	return nil
}

// plan is what Save will do to the entries in memory: keep the first keep of them, then
// add the rest.
type plan struct {
	keep uint64
	add  []Entry
}

func (p plan) last(snap uint64) uint64 { return snap + p.keep + uint64(len(p.add)) }

// plan checks entries against the log, without changing it. Entries must follow on from
// the log, or from an earlier entry after the snapshot, with indexes in order and terms
// that never go back. One that matches the log's entry at its index (the same term, type
// and data) is kept; from the first that differs on, the entries replace the log's tail,
// which must not be committed.
func (l *Log) plan(ents []Entry) (plan, error) {
	p := plan{keep: uint64(len(l.ents))}
	var before uint64 // the index of the entry before e in ents, or 0 for the first
	for _, e := range ents {
		last := p.last(l.snap.Index)
		switch {
		case len(e.Data) > maxData:
			return plan{}, fmt.Errorf("%w: entry %d has %d bytes; the limit is %d", errEntryTooBig, e.Index, len(e.Data), maxData)
		case e.Term == 0:
			return plan{}, fmt.Errorf("%w: entry %d", errTermZero, e.Index)
		case before != 0 && e.Index != before+1:
			return plan{}, fmt.Errorf("%w: entry %d after %d", errOutOfOrder, e.Index, before)
		case e.Index <= l.snap.Index:
			return plan{}, fmt.Errorf("%w: entry %d, and the snapshot ends at %d", errInSnapshot, e.Index, l.snap.Index)
		case e.Index > last+1:
			return plan{}, fmt.Errorf("%w: entry %d after %d", errGap, e.Index, last)
		}
		// The term of the entry before e, as the log will be once the entries before e
		// are in.
		prev := l.snap.Term
		switch k := e.Index - 1 - l.snap.Index; {
		case len(p.add) > 0:
			prev = p.add[len(p.add)-1].Term
		case k > 0:
			prev = l.ents[k-1].Term
		}
		if e.Term < prev {
			return plan{}, fmt.Errorf("%w: entry %d has term %d, after term %d", errEntryTermBack, e.Index, e.Term, prev)
		}
		before = e.Index
		if len(p.add) == 0 && e.Index <= last {
			old := l.ents[e.Index-l.snap.Index-1]
			if old.Term == e.Term && old.Type == e.Type && bytes.Equal(old.Data, e.Data) {
				continue // written again unchanged, as Compact or a retried Save does
			}
			if e.Index <= l.hs.Commit {
				return plan{}, fmt.Errorf("%w: entry %d (commit %d)", errCommittedChanged, e.Index, l.hs.Commit)
			}
			p.keep = e.Index - l.snap.Index - 1
		}
		c := Entry{Index: e.Index, Term: e.Term, Type: e.Type}
		if len(e.Data) > 0 {
			c.Data = bytes.Clone(e.Data) // empty data is nil, as it is after Open
		}
		p.add = append(p.add, c)
	}
	return p, nil
}

// setSnap moves the snapshot forward and drops the entries it holds. A snapshot that
// agrees with the log keeps the entries after it; one past the log's end, or one whose
// term differs from the log's entry at its index, replaces the whole log, as installing
// a leader's snapshot does.
func (l *Log) setSnap(s Snap) error {
	switch {
	case s.Index == 0 || s.Term == 0:
		return fmt.Errorf("%w: index %d, term %d", errSnapZero, s.Index, s.Term)
	case s.Index < l.snap.Index || (s.Index == l.snap.Index && s != l.snap):
		return fmt.Errorf("%w: a snapshot at %d after one at %d", errSnapBack, s.Index, l.snap.Index)
	case s.Index <= l.hs.Commit && s.Index <= l.lastIndex() && l.termAt(s.Index) != s.Term:
		return fmt.Errorf("%w: the snapshot at %d has term %d, the committed entry there %d", errSnapAgainstCommit, s.Index, s.Term, l.termAt(s.Index))
	}
	if s.Index <= l.lastIndex() && l.termAt(s.Index) == s.Term {
		l.ents = l.ents[s.Index-l.snap.Index:]
	} else {
		l.ents = nil
	}
	l.ents = l.ents[:len(l.ents):len(l.ents)]
	l.snap = s
	// A snapshot holds only committed entries: a local one is at or below the commit
	// index already, and a leader's is committed by the leader. Raft can't restart from
	// a commit index below its snapshot, so the snapshot raises it.
	l.hs.Commit = max(l.hs.Commit, s.Index)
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
		return nil, fmt.Errorf("%w: %w: %s: %w", ErrCorrupt, errSnapshotUnreadable, snapFile(s), err)
	}
	if len(b) < 4 || crc32.Checksum(b[4:], castagnoli) != binary.LittleEndian.Uint32(b) {
		return nil, fmt.Errorf("%w: %w: %s", ErrCorrupt, errSnapshotChecksum, snapFile(s))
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
