# Engineering notes

My dated working notebook: measurements, experiments, dead ends, and how each number was
produced. Output is copied from saved runs and shortened only where it says so.

## 2026-12-20: Phase 0, foundations

### Environment

| Item | Value |
|---|---|
| Build and test | WSL2, Ubuntu 24.04, with the repository on the Windows drive (`/mnt/c`) |
| Go | 1.26.0, pinned in `go.mod` |
| C compiler (needed by the race detector) | gcc 13.3.0 |
| Tools | pinned with checksums in [install-tools.sh](../tools/install-tools.sh) |

I build in WSL rather than on Windows because it is Linux, like CI and the later Kubernetes
nodes, and because Windows has no C compiler here. I expected H3 to need one too, since the
outline lists `h3-go` as a cgo binding. From v4.6.0 it is written in pure Go, so only the
race detector needs a compiler.

`go.mod` has a `go 1.26.0` line and no `toolchain` line. I wanted both, but `go mod tidy`
removes a `toolchain` line that names the same version as the `go` line.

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

`speed_kmh` was deleted from `LocationUpdate` in the working tree and compared with the
commit before it (`3039559`). The edit was then reverted.

```text
$ git diff --stat
 api/geodispatch/v1/location.proto | 1 -
 1 file changed, 1 deletion(-)
$ buf breaking --against .git#ref=HEAD
api/geodispatch/v1/location.proto:29:1:Previously present field "5" with name "speed_kmh" on message "LocationUpdate" was deleted without reserving the name "speed_kmh".
api/geodispatch/v1/location.proto:29:1:Previously present field "5" with name "speed_kmh" on message "LocationUpdate" was deleted without reserving the number "5".
exit status 100
```

The same deletion with the number and the name reserved is allowed, as intended:

```text
$ buf breaking --against .git#ref=HEAD   # field removed, number and name reserved
exit status 0
```

### A check with nothing to compare must not look like a pass

When the API is first added, `main` has no earlier version to compare with.
[check-breaking.sh](../tools/check-breaking.sh) handles that openly:

1. Every run first deletes a field from a copy of the API and requires `buf` to report it.
2. If the base has an API, the real comparison runs.
3. If the base has none, that is accepted only if none ever existed in its history, and CI
   shows a warning. If there used to be one, the check fails.

### Go 1.26.0 has known vulnerabilities

`govulncheck` reports 25 vulnerabilities that the code can reach, all in Go's own standard
library. All of them are fixed by Go 1.26.12. Nothing is deployed, so they are accepted by
ID in `.vulnaccept` until 2027-01-19. CI fails on anything that isn't listed, and on every
entry once its date has passed. Moving the Go version is the real fix.
