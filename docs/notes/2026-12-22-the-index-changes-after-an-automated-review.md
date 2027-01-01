## 2026-12-22: the index, changes after an automated review

An automated review of the index pull request found these, and they are fixed here:

- **Planted-fault proofs:** every check of this pull request was run at its final commit in
  a throwaway clone. Each check had to pass on the clean commit and fail with the fault
  planted (`evidence/2026-12-22/proofs-pr2`, and `proofs-pr2b` for the fixes below):
  - the nearest-k search stopping at k, a halved cell reach, and reversed tie-breaking;
  - an equal or an older seq accepted, a moved vehicle left in its old cell, and a wrong
    count of available vehicles;
  - out-of-range positions and resolutions accepted;
  - **the race detector, with the lock removed from `Nearest`:** the outline's
    "unsynchronised map access";
  - the fuzzer finding an out-of-range latitude that the seed inputs alone don't catch;
  - `fuzz.sh` with no fuzz target, and the long job with its test skipped or renamed.
- **One check failed its proof:** with the Earth's radius changed from H3's 6,371,007 m to
  6,378,137 m, the distance tests still passed, because their expected values were computed
  from the same constant. They are now written out, and a new test compares every distance
  with H3's own.
- **Invalid UTF-8 in a vehicle ID** was accepted, but protobuf can't send it back, so one
  such vehicle would have broken every query that found it. It is now refused.
- **The cell-reach test checked only cell corners.** It now also checks 200,000 random points
  per resolution, 24,000 of them crowded around the 12 pentagons. Each point must lie within
  the limit of the center of the cell H3 puts it in.
- **Tests that could pass without testing their claim:**
  - The cell-edge test now checks that the vehicle really is across the edge, and that the
    search really goes ring by ring.
  - The far-away search must finish within 10 seconds, or it fails instead of hanging.
  - The fuzz test now expects the one right error, in the documented order of the checks.
- **Names:** `UpdatedAt` is now `EventTime`, as in the API. It is the vehicle's clock, not
  the index's.
- **CI:**
  - `fuzz.sh` no longer skips a package whose tests don't build.
  - The test and fuzz jobs keep their failing inputs when they fail, so a failure can be
    replayed.
- **Wording:**
  - The 5-minute figure for 2 cores is an estimate.
  - "The answers are right" is now "strong evidence".
  - "Writers wait behind readers" is now one of two unproven explanations.

Answered rather than changed:

- **Counting rejected updates** (Phase 0's failure test) is the server's job, in the next
  pull request. The index only reports why it refused an update.
- **The long job can't pass by running nothing:** `testgate` fails when no test passed,
  shown with the test renamed (`proofs-pr2b/long-job-renamed.txt`).
- **The `faultinject` build tag in `.golangci.yml`** is used by the load generator's pull
  request. It stays so that the lint covers those files.

