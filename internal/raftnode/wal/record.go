package wal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
)

// A record on disk: the body's length (4 bytes) and CRC-32C (4 bytes), little-endian,
// then the body: one byte of type and the payload.
type record struct {
	typ  byte
	body []byte
}

func writeRecord(buf *bytes.Buffer, typ byte, payload []byte) {
	body := append([]byte{typ}, payload...)
	var h [headerSize]byte
	binary.LittleEndian.PutUint32(h[:4], uint32(len(body))) //nolint:gosec // G115: a body is at most maxRecord bytes; larger entries are refused before any record is written
	binary.LittleEndian.PutUint32(h[4:], crc32.Checksum(body, castagnoli))
	buf.Write(h[:])
	buf.Write(body)
}

// parse reads a segment's records. In the last segment, a record cut short at the end, or
// a last record that fails its checksum, or zeros to the end, are what a crash during a
// write leaves: parsing stops there, and good is where the valid records end. Anywhere
// else they are damage, and an error.
func parse(b []byte, last bool) (recs []record, good int64, err error) {
	off := 0
	for off < len(b) {
		torn := func(why string) error {
			if last {
				return nil
			}
			return fmt.Errorf("at byte %d: %s, and this is not the last segment", off, why)
		}
		if len(b)-off < headerSize {
			return recs, int64(off), torn("a record header is cut short")
		}
		n := int(binary.LittleEndian.Uint32(b[off:]))
		sum := binary.LittleEndian.Uint32(b[off+4:])
		switch {
		case n == 0 && allZero(b[off:]):
			return recs, int64(off), torn("zeros to the end")
		case n == 0 || n > maxRecord:
			return nil, 0, fmt.Errorf("at byte %d: a record of %d bytes", off, n)
		case off+headerSize+n > len(b):
			return recs, int64(off), torn("a record is cut short")
		}
		body := b[off+headerSize : off+headerSize+n]
		if crc32.Checksum(body, castagnoli) != sum {
			if off+headerSize+n == len(b) {
				return recs, int64(off), torn("the last record fails its checksum")
			}
			return nil, 0, fmt.Errorf("at byte %d: a record fails its checksum", off)
		}
		recs = append(recs, record{typ: body[0], body: body[1:]})
		off += headerSize + n
	}
	return recs, int64(off), nil
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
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
