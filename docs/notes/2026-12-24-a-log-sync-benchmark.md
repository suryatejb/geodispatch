# A log sync benchmark (2026-12-24)

An AI tool wrote this benchmark and these notes, and I have not reviewed them. The
election timeout's rule needs the slowest log write and sync on the disk a replica runs
on (the election timeout is
[#40](https://github.com/suryatejb/geodispatch/pull/40); the unplanned elections it
answers are issue [#42](https://github.com/suryatejb/geodispatch/issues/42)). My
measurements come only from main, so the benchmark comes first, on its own.

## What it measures

`BenchmarkSaveSync` (internal/raftnode/wal) opens a new log and times n calls of
`SaveAll`, each of one 200-byte entry and the hard state. That is the call a replica
makes for each Ready (internal/raftnode's storage), and for one small entry it writes
one frame and syncs it once. `BenchmarkSaveSyncMiB` does the same for a Ready of about
1 MiB of entries (4,096 of 256 bytes), about the most a follower gets in one message
beyond its first entry (`maxSizePerMsg` in internal/raftnode; etcd Raft counts each
entry's encoded size, so a message holds slightly fewer of these); it is still one
frame. That is a size a Ready reaches, not its largest. The entries hold random bytes,
so that a disk that compresses does not shrink them.

Each reports the median, the 99th percentile and the slowest call in milliseconds, and
the file syncs per call (Go's ns/op, the mean, and the bytes per second come with them,
and are not checked). A wrapper around the real file system counts each call's file
syncs, and the benchmark fails if any call did not sync.

As a replica does every 10,000 entries (its default `SnapshotEvery`), the benchmark
saves a snapshot and compacts the log once 10,000 entries have been saved since the
last, between two timed calls and outside their times and sync counts. So the log's
memory stays as a replica's does: without it, the 1 MiB benchmark's log would hold
hundreds of thousands of entries in memory, and its slowest calls could be the memory's
growth, not the disk.

What it leaves out:

- A larger Ready. Nothing bounds a Ready's entries to 1 MiB: one Ready can hold several
  messages a follower received, and a leader's holds every proposal since its last
  Ready (the replica sets no limit on those). A Ready larger than a frame holds is
  saved in several frames, each synced, so it costs more than one call here. The
  largest entry the log takes (64 MiB) is not measured either.
- A snapshot and its compaction. The replica takes them on the same goroutine that
  saves its Readys, so its messages wait for them: the snapshot's file, written and
  synced, and a new base segment of every entry after it, synced, with two directory
  syncs. They write and sync more than any call measured here, and their time is not
  measured.
- A new segment, started once the current one reaches 64 MiB. The small benchmark's
  2,000 calls write well under 1 MiB, and the 1 MiB benchmark's compaction every three
  calls starts a new base segment before the current one grows past about 3.5 MB, so no
  timed call starts a segment.
- Each run is one log on a disk nothing else is writing to. Three replicas on one disk,
  or a disk shared with other work, sync more slowly, and that is not measured here.

The log goes in the benchmark's temporary directory, so `TMPDIR` must be on the disk
being measured, not a tmpfs:

    TMPDIR=<a directory on that disk> go test -run '^$' -bench 'BenchmarkSaveSync$' \
        -benchtime 2000x -count 5 ./internal/raftnode/wal
    TMPDIR=<a directory on that disk> go test -run '^$' -bench 'BenchmarkSaveSyncMiB$' \
        -benchtime 200x -count 5 ./internal/raftnode/wal

Each of the five runs reports its own metrics. The rule needs the slowest call of all
of them, the largest max-ms, not a summary across runs such as benchstat's median.

The quantiles are the element at index q times n, rounded down, of the sorted times, or
the last element if that index is past the end: the 99th percentile of 100 calls is the
slowest of them.

## How it is checked

- `TestSaveSyncTimesSyncEachSave` runs the timed loop with each sync made 2 ms slower: one
  sorted time per call, each at least 2 ms (so the sync is inside the time), and at least
  one sync per call.
- `TestSaveSyncTimesSaveEveryEntry` runs the 1 MiB loop for five calls and reopens the
  log: it has the snapshot taken after the third call, the entries of the two calls
  after it, each of its size and not all zeros, and their commit; each call synced once.
- `TestSaveSyncMetrics` checks the metrics on known times (1 to 200 ms): the median, the
  99th percentile and the slowest, in milliseconds, the syncs per call, and an error for
  a call without a sync, for no calls, or for counts that do not match the times.
- `TestBenchmarkSaveSyncRuns` runs both benchmarks in every test run, CI's included, for
  20 calls each, and checks that each reports every metric and its bytes per call.
- `TestQuantile` checks the quantile's index, and that it stops at the last element.

The AI tool planted a fault for each check and ran them; the pull request names the run.
Those runs check the tests; they are not measurements, and I quote no number from them.
The AI tool will run the measurements from main after this merges, each with the
machine and the disk beside it, and record them in their own notes.
