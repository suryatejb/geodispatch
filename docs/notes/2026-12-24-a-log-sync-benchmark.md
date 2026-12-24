# A log sync benchmark (2026-12-24)

The election timeout's rule needs the slowest log write and sync on the disk a replica
runs on (see the election-timeout work on its own branch, issue
[#42](https://github.com/suryatejb/geodispatch/issues/42)). Measurements come only from
main, so the benchmark comes first, on its own.

`BenchmarkSaveSync` (internal/raftnode/wal) times n Saves on a new log, each of one
200-byte entry and the hard state: a replica does one such write and sync for each Ready
that holds entries. It reports the mean (ns/op), the median, the 99th percentile and the
slowest Save in milliseconds, and the syncs per Save. It counts the syncs through a
wrapper around the real file system and fails if any Save did not sync. The log goes in
the benchmark's temporary directory, so `TMPDIR` must be on the disk being measured:

    TMPDIR=<a directory on that disk> go test -run '^$' -bench BenchmarkSaveSync \
        -benchtime 2000x -count 5 ./internal/raftnode/wal

The quantiles are the element at index q times n, rounded down, of the sorted times: the
99th percentile of 100 Saves is the slowest of them.

`TestSaveSyncTimesSyncEachSave` checks the loop the benchmark times: one sorted, positive
time per Save, and at least one sync per Save. `TestQuantile` checks the quantile's index.

No numbers here: the measurements are run from main after this merges, each with the
machine and the disk beside it, and recorded in their own notes.
