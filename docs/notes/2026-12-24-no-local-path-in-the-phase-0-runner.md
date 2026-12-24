# No local path in the Phase 0 runner's failed-run files (2026-12-24)

An AI tool found this, wrote the change and these notes, and ran its tests; I have not
reviewed them.

`bench/baseline.sh` records a run that leaves no result in `runN.json.failed`, beside
where its result would be: the commit, then "no result, exit status N; see" and the run's
log. It named the log by its absolute path, which holds the local evidence folder, and a
whole run copies these files into `bench/results/phase0`, to be committed. So a Phase 0
run that left no result would have put a local path into this public repo. No committed
result has such a file: every Phase 0 run left a result.

The file now names the log relative to the evidence folder (`<date>/baseline/<setting>/runN.txt`).
A failed-run file already written in the older format could still sit in the staging
folder, and be skipped and copied as it is. So before a whole run copies anything into
`bench/results/phase0`, it now refuses if any staged file names the local evidence folder,
and leaves the repo's copy as it was.

`bench/test_baseline.sh` checks the failed-run file's second line exactly, that nothing a
whole run copies into `bench/results/phase0` holds the test's work folder (its runs' TMPDIR
is inside it too), and that a staged file in the older format stops the copy. Each check
is the first, or the only, check to fail for one of four planted faults: the absolute path
put back, a leading slash left in the relative name, the copy's refusal removed, and a
staged file naming the runs' temporary folder (which only the whole run's check of what
it copied can catch).

It came up in a review of the Phase 1 scripts (#47), whose runner had the same fault and
was fixed there before it was ever run.
