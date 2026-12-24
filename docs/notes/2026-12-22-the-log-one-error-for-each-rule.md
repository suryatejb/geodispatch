## 2026-12-22: the log, one error for each rule

I asked for each rule the log keeps to have its own error, and for the tests to
check errors with `errors.Is`, not the error's words. An AI tool made the change, and
also wrote the five record-level damage tests ahead of the Raft node, since they check
the same errors.

### What changed

- `errors.go` holds one unexported error for each rule: 37 of them, for the files in
  the directory, frames and records, the hard state, entries, snapshots, and a closed
  log. They stay unexported, so callers still see only `ErrCorrupt`, `ErrNoLog`,
  `ErrUnsafe` and `ErrInUse`; the Raft node stops on any of them and needs no more.
- Damage that `Open` finds wraps both `ErrCorrupt` and the rule's error. A `Save` or
  `SaveSnapshot` that the checks refuse returns the rule's error alone, as before.
- The replay check of a segment's header is split in two: a header naming another
  segment, and a header that is not valid.
- The tests check each refusal with `errors.Is` against the rule's error. The only check
  left that reads an error's words is the advice after `ErrUnsafe` not to reopen the log
  before the machine restarts, since those words are what the error is for.

### The five damage tests

These were required of the Raft node's pull request; they are here instead, since they
check the log alone:

- a short entry, a snapshot record of the wrong size, and a base flag above 1, each
  refused on replay;
- each framing error: a record header cut short inside a valid frame, a record that runs
  past its frame, and a frame of length 0. A frame of length 0 never passes the frame
  check, so it is refused as a damaged frame with a valid one after it; the error for a
  frame without records can't be reached from a segment, and the test says so;
- logs of several hand-built segments (`TestHandBuiltSegments`). Refused: a gap between
  segments, a header naming another segment, an empty segment before the last, a term
  that goes back, a gap in the entries, and a commit index that goes back across
  segments. Accepted: two good segments, and a newer base segment with the old one
  removed.

### How it is checked

Moving from words to errors must not weaken any check, so every planted fault of the
log was run again on a clean copy of commit `efbe020`:

- `evidence/2026-12-22/proofs-pr12`: 58 runs, all caught, none failing to build. They
  are the 48 faults of the log's own pull request, three of which run against two tests
  each (their own, and the crash test), so 51 runs; the five new damage faults, each
  rule's check removed; the fuzz run; and the CI crash step.
- `evidence/2026-12-22/proofs-r4-on-sentinels`: 22 runs, 21 caught. They are the 14 of
  the fourth review, the 4 runs of the lock's 3 faults (one fault run against two
  tests), and the 4 from the review of pull request 10.

The run not caught is `os-no-flock` against `TestLogIsLocked`. It is not a gap. That
fault removes the real `flock`. When the fourth review's faults were run, on `025a2cf`,
`TestLogIsLocked` had a part on a real disk, and that part caught it. Commit `85e5f7e`
then moved that part, with the same check, into `TestSecondOpenInTheSameProcessFails`.
The fault list kept the old test name. In the same run, the same fault was caught by
the two tests that now use the real lock (`os-no-flock-same-process` and
`os-no-flock-other-process`).

This pull request's first review found no blockers. It had two should-fix findings:

- four refusals were still checked only for an error. A committed entry changed, a
  snapshot against a commit, and two snapshots that go back now each check the rule's
  error, and that the error is not `ErrCorrupt`;
- the run counts above, which I had given without their breakdown.

Its nits, all fixed:

- the newer-base good case now holds, in the older segment, a commit index that replay
  would refuse, so it passes only if replay starts at the newer base;
- `TestDamageIsRefused` checks that the error names the file to look at: an unknown
  file, the snapshot, or the damaged or missing segment;
- a new test reaches the two errors no test reached: a frame without records
  (`records` of an empty body) and a call after `Close`;
- the record helpers have longer names;
- a doc comment is back on its test;
- one rule error had a "wal:" prefix the others lack, and no longer has it. `errClosed`
  keeps it, since a caller gets it on its own, not inside another error.

Seven faults for these new checks were each caught on a clean copy of `5ccdaec`
(`evidence/2026-12-22/proofs-pr12-review`). Three of them showed that the four checks
still printed their old messages ("was accepted", or "was changed") when another rule
had refused the call. They now print the error, and the seven were caught again on
`550c0c2` (`proofs-pr12-review-b`).

A second review, of those fixes, found no blockers and two should-fix findings, both
fixed: the error for a missing snapshot did not name the snapshot's file, and only five
of the damage cases checked that the error names a file. Now every case states the file
its error must name, except snapshots with no segment, where no one file is to blame.
Its nits are fixed too: the unknown-file error has a colon before the name,
`SaveSnapshot` and `Compact` after `Close` are checked like `Save`, and the wording
above. Five faults for these checks were each caught on a clean copy of `d70784a`
(`evidence/2026-12-22/proofs-pr12-review2`): the name removed from the missing-segment,
missing-snapshot and empty-segment errors; `Compact` working after `Close`; and
`SaveSnapshot` after `Close` wrapped in `ErrCorrupt`.

A third review, of those fixes, found no blockers and one should-fix: three of the
new name checks (an older segment cut short, a byte flipped mid-segment, a huge frame
length) went through an error that no fault had taken the name out of. With the
segment's name removed from that error, on a clean copy of `675bfb9`, four damage cases
fail
(`evidence/2026-12-22/proofs-pr12-review3b`; the first try, `proofs-pr12-review3`,
planted nothing because the fault was missing from my list, and its README says so).
Its two nits are answered, not changed: the colon in the unknown-file error is wording,
which the tests leave alone; and the error for snapshots with no segment names no file
because no one file is at fault, so it is left as it is.

The whole package's tests pass with the race detector, and lint finds nothing.

