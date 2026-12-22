package wal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
)

// On disk, a segment is a sequence of frames, one for each write the log makes. A frame
// is a 12-byte header, then the body: its records, each one byte of type, the payload's
// length (4 bytes) and the payload. The header is the body's length, a CRC-32C of the
// segment's number, the frame's offset in the segment and that length, and a CRC-32C of
// the body, all little-endian. A frame is valid only at its own place in its own
// segment. So a stale block of another segment can pass for one only if that segment
// had the same number (a number is used again after a failed Compact or new segment),
// and only on a file system that can show a file's old blocks after a crash, which ext4
// in its default mode and xfs are documented not to do. Bytes inside an entry's data
// pass only if they were built for the exact segment and offset where they land; behind
// a torn write, such a frame makes Open refuse the log, a risk to availability, not to
// safety. Most bytes that are not a frame fail on the header alone, without hashing a
// body.
//
// A write is a frame so that a crash during it can be told from damage. A crash during a
// write may leave any part of that one frame: cut short, with blocks never written, or
// with its later blocks written and its earlier ones not. It can't leave a valid frame
// after it, because the log writes the next frame only once this one is synced. So in
// the last segment, a frame that fails is a torn write if no valid frame follows it, and
// damage otherwise.
type record struct {
	typ  byte
	body []byte
}

const (
	frameHeader = 12 // length and checksums of a frame
	recHead     = 5  // type and length of a record
)

// maxFrame is the largest frame body: a Save of more than this is refused. A variable,
// so that a test can lower it.
var maxFrame = 256 << 20

// frameBuf collects the records of one frame.
type frameBuf struct{ bytes.Buffer }

func (f *frameBuf) add(typ byte, payload []byte) {
	f.WriteByte(typ)
	var n [4]byte
	binary.LittleEndian.PutUint32(n[:], uint32(len(payload))) //nolint:gosec // G115: a payload is at most maxData plus 20 bytes; larger entries are refused before any record is made
	f.Write(n[:])
	f.Write(payload)
}

// frame returns the records collected as one frame on disk, at offset off of segment seq.
func (f *frameBuf) frame(seq, off uint64) []byte {
	body := f.Bytes()
	out := make([]byte, frameHeader, frameHeader+len(body))
	binary.LittleEndian.PutUint32(out, uint32(len(body))) //nolint:gosec // G115: callers keep a frame under maxFrame
	binary.LittleEndian.PutUint32(out[4:], headSum(seq, off, out[:4]))
	binary.LittleEndian.PutUint32(out[8:], crc32.Checksum(body, castagnoli))
	return append(out, body...)
}

// headSum is the checksum of a frame's place (segment and offset) and length.
func headSum(seq, off uint64, length []byte) uint32 {
	var b [20]byte
	binary.LittleEndian.PutUint64(b[:], seq)
	binary.LittleEndian.PutUint64(b[8:], off)
	copy(b[16:], length)
	return crc32.Checksum(b[:], castagnoli)
}

// frameAt returns the body of a valid frame at off in segment seq, if there is one.
func frameAt(b []byte, off int, seq uint64) ([]byte, bool) {
	if len(b)-off < frameHeader {
		return nil, false
	}
	n := binary.LittleEndian.Uint32(b[off:])
	if n == 0 || int64(n) > int64(maxFrame) || int64(n) > int64(len(b)-off-frameHeader) {
		return nil, false
	}
	if headSum(seq, uint64(off), b[off:off+4]) != binary.LittleEndian.Uint32(b[off+4:]) { //nolint:gosec // G115: off is at least 0
		return nil, false
	}
	body := b[off+frameHeader : off+frameHeader+int(n)]
	if crc32.Checksum(body, castagnoli) != binary.LittleEndian.Uint32(b[off+8:]) {
		return nil, false
	}
	return body, true
}

// parse reads a segment's frames into records. good is where the valid frames end. In
// the last segment, a frame that fails with no valid frame after it is a torn write:
// parsing stops there. Anywhere else a frame that fails is damage, and an error; so is a
// valid frame whose records don't parse.
func parse(b []byte, seq uint64, last bool) (recs []record, good int64, err error) {
	off := 0
	for off < len(b) {
		body, ok := frameAt(b, off, seq)
		if !ok {
			if !last {
				return nil, 0, fmt.Errorf("at byte %d: a frame is damaged, and this is not the last segment", off)
			}
			for later := off + 1; later < len(b); later++ {
				if _, ok := frameAt(b, later, seq); ok {
					return nil, 0, fmt.Errorf("at byte %d: a frame is damaged, and a valid one follows at byte %d", off, later)
				}
			}
			return recs, int64(off), nil
		}
		rs, err := records(body)
		if err != nil {
			return nil, 0, fmt.Errorf("at byte %d: %w", off, err)
		}
		recs = append(recs, rs...)
		off += frameHeader + len(body)
	}
	return recs, int64(off), nil
}

// records splits a frame's body into its records.
func records(body []byte) ([]record, error) {
	var recs []record
	for len(body) > 0 {
		if len(body) < recHead {
			return nil, errors.New("a record header is cut short inside a valid frame")
		}
		n := binary.LittleEndian.Uint32(body[1:])
		if int64(n) > int64(len(body)-recHead) {
			return nil, errors.New("a record runs past the end of its frame")
		}
		recs = append(recs, record{typ: body[0], body: body[recHead : recHead+int(n)]})
		body = body[recHead+int(n):]
	}
	if len(recs) == 0 {
		return nil, errors.New("a frame holds no records")
	}
	return recs, nil
}

type header struct {
	seq  uint64
	base bool // holds everything needed: the segments before it can be removed
}

func encodeHeader(h header) []byte {
	b := binary.LittleEndian.AppendUint32(nil, Format)
	b = binary.LittleEndian.AppendUint64(b, h.seq)
	if h.base {
		return append(b, 1)
	}
	return append(b, 0)
}

func decodeHeader(r record) (header, error) {
	switch {
	case r.typ != recHeader || len(r.body) != 13:
		return header{}, errors.New("not a segment header")
	case binary.LittleEndian.Uint32(r.body) != Format:
		return header{}, fmt.Errorf("segment format %d; this replica reads %d", binary.LittleEndian.Uint32(r.body), Format)
	case r.body[12] > 1:
		return header{}, errors.New("bad base flag")
	}
	return header{seq: binary.LittleEndian.Uint64(r.body[4:]), base: r.body[12] == 1}, nil
}

func encodeState(hs HardState) []byte {
	b := binary.LittleEndian.AppendUint64(nil, hs.Term)
	b = binary.LittleEndian.AppendUint64(b, hs.Vote)
	return binary.LittleEndian.AppendUint64(b, hs.Commit)
}

func decodeState(b []byte) (HardState, error) {
	if len(b) != 24 {
		return HardState{}, fmt.Errorf("hard state of %d bytes", len(b))
	}
	return HardState{Term: binary.LittleEndian.Uint64(b), Vote: binary.LittleEndian.Uint64(b[8:]),
		Commit: binary.LittleEndian.Uint64(b[16:])}, nil
}

func encodeEntry(e Entry) []byte {
	b := binary.LittleEndian.AppendUint64(make([]byte, 0, 20+len(e.Data)), e.Index)
	b = binary.LittleEndian.AppendUint64(b, e.Term)
	b = binary.LittleEndian.AppendUint32(b, e.Type)
	return append(b, e.Data...)
}

func decodeEntry(b []byte) (Entry, error) {
	if len(b) < 20 {
		return Entry{}, fmt.Errorf("entry of %d bytes", len(b))
	}
	e := Entry{Index: binary.LittleEndian.Uint64(b), Term: binary.LittleEndian.Uint64(b[8:]), Type: binary.LittleEndian.Uint32(b[16:])}
	if len(b) > 20 {
		e.Data = bytes.Clone(b[20:]) // empty data is nil, as it is after Save
	}
	return e, nil
}

func encodeSnap(s Snap) []byte {
	return binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint64(nil, s.Index), s.Term)
}

func decodeSnap(b []byte) (Snap, error) {
	if len(b) != 16 {
		return Snap{}, fmt.Errorf("snapshot record of %d bytes", len(b))
	}
	return Snap{Index: binary.LittleEndian.Uint64(b), Term: binary.LittleEndian.Uint64(b[8:])}, nil
}
