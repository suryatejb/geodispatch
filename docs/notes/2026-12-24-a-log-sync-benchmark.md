# A log sync benchmark (2026-12-24)

An AI tool wrote this benchmark and these notes, and I have not reviewed them. The
election timeout's rule needs the slowest log write and sync on the disk a replica runs
on (the election-timeout work is on its own branch; issue
[#42](https://github.com/suryatejb/geodispatch/issues/42)). My measurements come only from
main, so the benchmark comes first, on its own.

## What it measures

`BenchmarkSaveSync` (internal/raftnode/wal) opens a new log and times n calls of
`SaveAll`, each of one 200-byte entry and the hard state. That is the call a replica makes
for each Ready (internal/raftnode's storage), and for one small entry it writes one frame
and syncs it once. The benchmark reports the median, the 99th percentile and the
slowest call in milliseconds, and the file syncs per call (Go's ns/op, the mean, comes
with them, and is not checked). A wrapper around the real file system counts each call's file syncs, and
the benchmark fails if any call did not sync.

What it leaves out:

- A Ready with several entries writes a larger frame, and one with more than a frame holds
  is saved in several frames, each synced: both take longer. 200 bytes is a small
  assignment command, not the largest. For a Ready of k frames, the rule should count k
  of the slowest calls in a row.
- A new segment, started once the current one reaches 64 MiB, costs a file creation and
  more syncs. 2,000 calls of about 250 bytes write well under 1 MiB, so no run here starts
  one: the slowest call measured is not a segment's start.

The log goes in the benchmark's temporary directory, so `TMPDIR` must be on the disk
being measured, not a tmpfs:

    TMPDIR=<a directory on that disk> go test -run '^$' -bench BenchmarkSaveSync \
        -benchtime 2000x -count 5 ./internal/raftnode/wal

The quantiles are the element at index q times n, rounded down, of the sorted times: the
99th percentile of 100 calls is the slowest of them.

## How it is checked

- `TestSaveSyncTimesSyncEachSave` runs the timed loop with each sync made 2 ms slower: one
  sorted time per call, each at least 2 ms (so the sync is inside the time), and at least
  one sync per call.
- `TestSaveSyncMetrics` checks the metrics on known times (1 to 200 ms): the median, the
  99th percentile and the slowest, in milliseconds, the syncs per call, and an error for
  a call without a sync, for no calls, or for counts that do not match the times.
- `TestBenchmarkSaveSyncRuns` runs the benchmark itself in every test run, CI's included,
  for 20 calls, and checks that it reports every metric.
- `TestQuantile` checks the quantile's index.

The AI tool planted a fault for each check and ran them; the pull request names the run.
Those runs check the tests; they are not measurements, and I quote no number from them.
The measurements are run from main after this merges, each with the machine and the disk
beside it, and recorded in their own notes.
