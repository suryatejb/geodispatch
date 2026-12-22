# Engineering notes

My dated working notebook: measurements, experiments, dead ends, and how each number was
produced. Output is copied from saved runs and shortened only where it says so.

Raw output stays outside the repository, in a local evidence folder, one subfolder per
day: `evidence/<date>/<file>` below means that folder. It is not published, so every entry
also says how the run was made and can be repeated.

## 2026-12-20: Phase 0, foundations

### Environment

| Item | Value |
|---|---|
| Build and test | WSL2, Ubuntu 24.04, with the repository on the Windows drive (`/mnt/c`) |
| Go | 1.26.12, pinned in `go.mod` (1.26.0 at first; see below) |
| C compiler (needed by the race detector) | gcc 13.3.0 |
| Tools | pinned with checksums in [install-tools.sh](../tools/install-tools.sh) |

I build in WSL rather than on Windows because it is Linux, like CI and the later Kubernetes
nodes, and because Windows has no C compiler here. I expected H3 to need one too, since the
outline lists `h3-go` as a cgo binding. From v4.6.0 it is written in pure Go, so only the
race detector needs a compiler.

`go.mod` has a `go` line and no `toolchain` line. I wanted both, but `go mod tidy` removes a
`toolchain` line that names the same version as the `go` line.

### Which breaking-change rules, and why

`buf` offers four sets of rules, from strict to loose: `FILE`, `PACKAGE`, `WIRE_JSON` and
`WIRE`. I use `WIRE_JSON`, plus two single rules.

- **What has to hold:** during a rolling upgrade (Phase 7), old and new binaries exchange
  messages. `WIRE_JSON` fails any change that would stop them understanding each other.
- **Why not the stricter `FILE`:** it also protects generated source code used by other
  repositories. Mine is used only here, where the compiler already finds such breaks. `FILE`
  would also forbid ever removing a field, even safely.
- **Why two rules more:** `WIRE_JSON` looks only at messages. Removing a method or a service
  breaks an old client just as badly, so `RPC_NO_DELETE` and `PACKAGE_SERVICE_NO_DELETE`
  are added by name.

### Proof that the check can fail

`speed_kmh` was deleted from `LocationUpdate` in the working tree and compared with `HEAD`,
which was then commit `3039559`. The edit was then reverted.

```text
$ git diff --stat
 api/geodispatch/v1/location.proto | 1 -
 1 file changed, 1 deletion(-)
$ buf breaking --against .git#ref=HEAD
api/geodispatch/v1/location.proto:29:1:Previously present field "5" with name "speed_kmh" on message "LocationUpdate" was deleted without reserving the name "speed_kmh".
api/geodispatch/v1/location.proto:29:1:Previously present field "5" with name "speed_kmh" on message "LocationUpdate" was deleted without reserving the number "5".
exit status 100
```

This was repeated on the same day after the move to Go 1.26.12, with the same result. The raw
output of that run, including the edit and the clean check after reverting it, is saved
outside the repository as `evidence/2026-12-20/a3-breaking.txt`.

The same deletion with the number and the name reserved is allowed, as intended. The run
above didn't save this case; it was repeated on 2026-12-22 and saved as
`evidence/2026-12-22/proofs-pr1b/breaking-reserved-allowed.txt`:

```text
$ bash tools/check-breaking.sh HEAD   # speed_kmh removed, number and name reserved
self-test: buf reports a deleted field
no breaking changes against HEAD
exit status 0
```

### The rules themselves can't be weakened unnoticed

`buf breaking` takes its rules from the `buf.yaml` of the code being checked. A change
could therefore add an exception to the rules and break the API in the same commit, and the
check would pass. So when `buf.yaml` differs from the base, the check runs a second time
with the base's rules. Proof: with an `ignore` for `query.proto` added to `buf.yaml` and a
field deleted from it, `buf breaking` alone accepts the change, and the check fails on the
second run (`evidence/2026-12-22/proofs-pr1c/breaking-weakened-rules.txt`). Two earlier
attempts proved nothing and are kept beside it: one had the wrong path in `ignore`, and one
ignored `location.proto`, which also switched off the self-test.

### A check with nothing to compare must not look like a pass

When the API is first added, `main` has no earlier version to compare with.
[check-breaking.sh](../tools/check-breaking.sh) handles that openly:

1. Every run first deletes a field from a copy of the API and requires `buf` to report it.
2. If the base has an API, the real comparison runs.
3. If the base has none, that is accepted only if none ever existed in its history, and CI
   shows a warning. If there used to be one, the check fails.

### Known vulnerabilities

With Go 1.26.0, `govulncheck` reported 25 vulnerabilities that the code can reach, all in
Go's own standard library and all fixed by Go 1.26.12. They were accepted by ID in
`.vulnaccept` for a short time, and then I moved to Go 1.26.12 and removed the entries.
That first run's output wasn't saved. It was repeated on 2026-12-22 in a throwaway copy of
this pull request with the `go` line set back to 1.26.0
(`evidence/2026-12-22/proofs-pr1b/vuln-go1.26.0.txt`).

With the standard library clean, one more showed up: GO-2026-7052 in `golang.org/x/net`
v0.60.0, which gRPC pulls in (saved as `evidence/2026-12-20/a1-vuln.txt`). Version 0.64.0 fixes it. After both upgrades `govulncheck`
finds nothing reachable, and `.vulnaccept` lists nothing.

`tools/vulngate` fails CI on any reachable vulnerability not listed in `.vulnaccept`. A
listed one stops being accepted on its expiry date, and a date more than 90 days ahead is
refused, so no acceptance is permanent. A listed ID that no longer appears is reported, so
the list doesn't fill up with old entries.

### Nothing needs cgo

`h3-go` used to need cgo, and a dependency like that would make cross-compiling and static
builds harder. The outline still assumes it does (section 6); I've left its wording as it
is. The index pull request adds `h3-go` v4.6.0, and the check then passing with it is the
evidence that it has no cgo files. [check-nocgo.sh](../tools/check-nocgo.sh) fails CI if one comes back. A
build with `CGO_ENABLED=0` alone is not enough: a package can carry a cgo version and a
pure Go version of the same code, and the build then quietly picks the pure Go one. So the
script first lists every dependency outside the standard library that has cgo files, and
fails if there is one. Then it builds and vets everything without cgo.

Proof that it can fail: with a file importing `"C"` planted in a throwaway copy, it reports
the package and exits 1 (saved as `evidence/2026-12-20/a1-nocgo-planted.txt`). A first
attempt planted the file in a package that doesn't exist on this branch; the check passed,
correctly, and that attempt proves nothing.

### How CI gets Go

Every CI job installs Go through one shared step (`.github/actions/go`, which runs
`tools/install-go.sh`). It reads the version from the `go` line of `go.mod`, downloads that
archive from go.dev, and installs it only if its SHA-256 matches the one in
`tools/go.sha256`, copied from Go's official release list. `GOTOOLCHAIN=local` stops Go
from downloading a different toolchain on its own.

With one digit group of the checksum changed, the step fails and installs nothing (saved
as `evidence/2026-12-20/c1-go-checksum.txt`):

```text
/tmp/tmp.P883zBak6x/go1.26.12.linux-amd64.tar.gz: FAILED
sha256sum: WARNING: 1 computed checksum did NOT match
checksum mismatch for go1.26.12.linux-amd64.tar.gz: not installing it
exit status 1
```

`actions/setup-go` also cached Go's downloaded modules and build output between runs. The
shared step doesn't, so jobs may take a little longer.

## 2026-12-22: changes after an automated review

An automated review of this pull request found these, and they are fixed here:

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
  a deleted `.proto` passed the check. [check-generated.sh](../tools/check-generated.sh) now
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

