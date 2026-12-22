package wal

import "errors"

// Each rule the log keeps has its own error, so that a caller or a test can tell, with
// errors.Is, which rule refused a call. Damage found by Open wraps ErrCorrupt as well; a
// Save or SaveSnapshot that the checks refuse returns the rule's error alone, and the log
// takes later calls.
var (
	// The files in the log's directory.
	errUnexpectedFile      = errors.New("unexpected file")
	errSnapsWithoutSegment = errors.New("there are snapshots but no segment")
	errEmptySegment        = errors.New("a segment that is not the last is empty")
	errNoValidFrame        = errors.New("no segment holds a valid frame")
	errNotBase             = errors.New("the oldest segment is not a base segment")
	errMissingSegment      = errors.New("a segment is missing")
	errWrongSegment        = errors.New("a segment's header names another segment")
	errSnapshotUnreadable  = errors.New("the snapshot the log names can't be read")
	errSnapshotChecksum    = errors.New("a snapshot fails its checksum")

	// Frames and records.
	errDamagedFrame     = errors.New("a frame is damaged, and this is not the last segment")
	errFrameBeforeValid = errors.New("a frame is damaged, and a valid one follows")
	errShortRecordHead  = errors.New("a record header is cut short inside a valid frame")
	errRecordPastFrame  = errors.New("a record runs past the end of its frame")
	errEmptyFrame       = errors.New("a frame holds no records")
	errNotHeader        = errors.New("not a segment header")
	errFormat           = errors.New("a segment format this replica does not read")
	errBaseFlag         = errors.New("a bad base flag")
	errStateSize        = errors.New("a hard state record of the wrong size")
	errEntrySize        = errors.New("an entry record too short")
	errSnapRecordSize   = errors.New("a snapshot record of the wrong size")
	errUnknownRecord    = errors.New("a record of an unknown type")

	// The hard state.
	errTermBack      = errors.New("the term goes back")
	errSecondVote    = errors.New("a second vote in one term")
	errCommitBack    = errors.New("the commit index goes back")
	errCommitPastEnd = errors.New("the commit index is past the last entry")

	// Entries.
	errEntryTooBig      = errors.New("an entry over the size limit")
	errSaveTooBig       = errors.New("a Save over the frame limit")
	errTermZero         = errors.New("an entry of term 0")
	errOutOfOrder       = errors.New("entries out of order")
	errInSnapshot       = errors.New("an entry inside the snapshot")
	errGap              = errors.New("an entry that leaves a gap")
	errEntryTermBack    = errors.New("an entry's term goes back")
	errCommittedChanged = errors.New("a committed entry would change")

	// Snapshots.
	errSnapZero          = errors.New("a snapshot at index or term 0")
	errSnapBack          = errors.New("a snapshot that goes back")
	errSnapAgainstCommit = errors.New("a snapshot that disagrees with a committed entry")

	errClosed = errors.New("wal: log is closed")
)
