## 2026-12-22: foundations, changes after an automated review

An automated review of the foundations pull request found these, and they are fixed here:

- **API, before any client exists:**
  - `lat` and `lng` are now `optional` in `LocationUpdate` and `FindNearestRequest`. In
    proto3, a missing `double` reads as 0, so an update without a position would have been
    taken as a fix at 0°, 0°. Now a missing position can be refused.
  - `NearbyVehicle.updated_at` is now `event_time`: it is the vehicle's own time, not the
    time the index changed. A later freshness measure must not mistake one for the other.
  - The limits are part of the contract: at most 1,000 updates per request, k from 1 to
    100, both refused with `INVALID_ARGUMENT` beyond that. A batch is applied in order.
  - `vehicle_id` lengths count Unicode code points, not bytes.
- **Link check:** it missed links with a title, links in angle brackets, reference
  definitions, and HTML `href` and `src`. It now checks all of them, and reads file names
  with `git ls-files -z`. Proof: each of five broken forms fails it
  (`evidence/2026-12-22/proofs-pr1b/links-*.txt`).
- **Generated code:** `buf generate` never deletes a file, so generated code left over from
  a deleted `.proto` passed the check. [check-generated.sh](../../tools/check-generated.sh) now
  also fails on a generated file without its `.proto`
  (`evidence/2026-12-22/proofs-pr1b/generated-orphan.txt`).
- **CI on main:** a newer run cancelled an older one on `main` too, so a commit on `main`
  could end up without a complete run. Only pull-request runs are cancelled now.
- **Go's path in CI:** `$HOME/go/bin` was added after the checked Go, and could have put a
  different `go` first. Nothing needs it, so it is gone.

Two findings are answered rather than changed:

- `tools/testgate` judges "no test ran" over the whole run, not per package, because CI
  also runs filtered subsets in which most packages match nothing. Its comment says so.
- Pushes to branches other than `main` and `phase0/**` get no push run. Pull requests run
  every job anyway, so nothing goes unchecked.

