## 2027-01-01: the Phase 1 runner records where its memory figure came from

An AI tool wrote this change and these notes; I have not reviewed them. No Phase 1
measurement has been made yet, so the rules it adds come before any run.

The reviews of the failover runner (`bench/failover.sh`, #75), which copies
`bench/phase1.sh`'s design, found gaps that `phase1.sh` has too (#77). None had led to a
wrong result: the evidence folder has no `phase1-results` yet, and every call in the
runner's tests sets `PHASE1_EVIDENCE`.

- **The memory hook.** `PHASE1_MEMINFO` replaces `/proc/meminfo` for the runner's tests.
  Left set in a shell, it would have skipped the 3 GB check in a real call, and nothing
  would have shown it. Now it is refused without `PHASE1_EVIDENCE`, and each run's
  `runN.memory` says how much memory was available before it and where that figure came
  from. A run counts only if it came from `/proc/meminfo`.
- **Every attempt is listed.** A new commit gives a fresh results folder, and a whole
  call replaces `bench/results/phase1`, so an earlier attempt at another commit stayed
  only outside the repository. A whole call now writes `attempts.md` beside the results:
  one line per commit whose attempt is recorded in the evidence folder the call used
  (several calls at one commit make one attempt, which started with the first), in the
  order they started (each attempt's folder has an `attempt-started` time), with how
  many of its 24 runs count and the target's verdict, the reported one marked. It says
  which folder that was: the default one, or one set by `PHASE1_EVIDENCE`, for the
  script's tests, whose runs are not a measurement; attempts recorded in any other
  folder are not listed. The summary says it too ("Evidence folder: ..."). The
  measurements use the default folder: the script does not enforce that (its tests need
  another folder), so the pull request that commits the results will check both
  sentences.
- **No attempt from a refused call.** The attempt's folder used to be made before the
  lock and the checks, so a refused call could leave an empty one. It is now made just
  before its first run.
- **The tests can't reach the real evidence folder.** They put a `cmd.exe` that answers
  nothing first on `PATH`, so a call that loses `PHASE1_EVIDENCE` (a planted fault, say)
  stops at "not in WSL" rather than writing there. They first unset the script's hooks
  and the Go settings, and give Go an empty settings file of their own (`GOENV`),
  whatever the caller's shell has; the rest of the caller's environment (`PATH`, `HOME`
  and `GOTOOLCHAIN` among it) does reach them.
- **A clean tree.** A tree that is not clean now also includes an untracked file that a
  local setting hides from `git status`, an ignored Go source or module file, and a
  tracked file marked assume-unchanged or skip-worktree. Each listing is read whole, with
  git itself picking the Go files: an early exit of `grep -q` in a pipe would kill git
  with SIGPIPE, which `!` under `pipefail` turns into "clean" (found in the second review;
  inferred from how git and pipes work, not observed: a test with a long listing of
  ignored files is meant to catch it, and the planted fault that brings the pipe back
  checks that it does). A git that fails any of the three listings means not clean, and a
  test makes each one fail. The refusal names what it found. The ignored check errs on the
  side of refusing: it also refuses Go files no build includes (`_test.go` files, say).
- **One Go set-up.** A call is refused if any of the Go variables that change a build or a
  run is set in the environment (`GOWORK`, `GOEXPERIMENT`, `CGO_ENABLED`, `GODEBUG`,
  `GOMAXPROCS`, `GOGC`, `GOMEMLIMIT`); if `GOFLAGS` has any word but `-buildvcs` or
  `-buildvcs=true` (`-buildvcs=false` would leave the results without their commit, so no
  run could count); if `go env` (which includes what `go env -w` set) gives a
  `GOEXPERIMENT`, `CGO_ENABLED`, `GOAMD64`, `GOFIPS140`, `GOARCH` or `GOOS` other than
  Go's default; or if `go` fails any of the four calls that read the set-up (a test makes
  each one fail). The runs, and those calls, use `GOWORK=off`. The Go version and those
  settings are recorded with the attempt (`go-setup`, also in the summary), before its
  start time, so an attempt with a start always has them. The checks run again before every
  run, and after every run that leaves a result, since each run builds afresh, in two builds that each read the set-up
  when they start. A change found before a run stops the call; one found after a run (made
  after the check before it, or during its builds) also marks that run as not counting
  (found in the third review), and so does a set-up refused after a run. A run that leaves
  no result (so it never counts) is not checked after it; the check before the next run
  covers it. After a call's last run, nothing in that call does: a later call's checks
  catch a set-up that is still refused, or another set-up at the same commit and in the
  same folder, but not a change undone before that call. (Corrected by the Phase 1 nits
  cleanup; this line first said the next call's checks covered it.) A change made during a run and undone before
  its end is not seen. A later call at the same commit with another Go set-up is refused,
  and so is one whose attempt has a start but no `go-setup`. So an attempt's runs share
  one set-up, as far as these settings show. Not refused: `CC` and the other `CGO_`
  variables, and a `GOTOOLCHAIN` set alone (it is recorded, so a change between calls is
  refused).
- **A signal stops the runs.** Before, the runner had no trap. From how bash handles
  signals (inferred, not observed): TERM or HUP ended the runner at once and left the
  run in progress going; an INT sent to the runner alone made it wait for the run and
  then go on to the next. Ctrl-C at a terminal reached both scripts, but not the
  replicas or the generator, which run under `timeout` in process groups of their own;
  `tools/assigntest.sh`, waiting on its generator's pipeline, ended only once the
  generator had, so both scripts ended then. Now the run is waited for in
  the background, and a signal sends TERM to `tools/assigntest.sh`, which stops its
  replicas and its generator as it exits. Before, a TERM ended `tools/assigntest.sh` at
  once and stopped its replicas, but not its generator, which it never listed among the
  processes to stop, so (inferred from the code) the generator went on for up to about
  281 s, aimed at replicas that were gone. What stops the generator now is that it runs
  in the background and is listed. `tools/assigntest.sh` also traps INT, TERM and HUP,
  to exit through its cleanup with 128 plus the signal. Without that trap, a TERM would
  also end it through its cleanup (the AI tool checked, with GNU bash 5.2.21 in WSL,
  that a script with an EXIT trap and no TERM trap, sent TERM during a pipeline in the
  foreground, runs its EXIT trap at once and ends with 143). With it, a TERM during a
  step in the foreground (a build or a check) waits for that step to end. The cleanup
  ignores a second signal, so that it is not cut short. The run in progress stays recorded as cut
  off and does not count, and no later run starts. A signal ignored when the runner
  started (INT, for a background job of a script) can't be trapped; only TERM is tested.
  The generator's output now appears in the run's log when it ends, not as it runs.
- **A whole call fails if its summary finds a problem**, even when each run counts on its
  own (runs from two machine set-ups, say). It used to end with exit 0.
- The evidence folder's path is made absolute before use.

Most of these are the changes the reviews of the failover runner asked of it; the rest
came from this change's own review.

### The known-bad inputs

- `bench/test_summarize_phase1.py`: a run whose memory figure came from the hook, or has
  none, does not count, in the summary and in `--check`; the attempts are listed in the
  order they started (one with no start first), with their counts and verdicts, the
  reported one marked.
- `bench/test_summarize_phase1.py`: the list of attempts says which evidence folder it
  covers.
- `bench/test_summarize_phase1.py`: the summary says which evidence folder its runs came
  from, and the Go set-up.
- `bench/test_phase1.sh`: the memory hook without `PHASE1_EVIDENCE` is refused; without
  `PHASE1_EVIDENCE` outside WSL, no run is made; runs whose memory figure came from the
  hook do not count; too little memory and the lock each stop a call and leave no attempt;
  a whole call at a second commit lists both attempts, the second marked, and the list and
  the summary say they come from a folder set by `PHASE1_EVIDENCE`; each of the seven Go
  variables set is refused, and so are `GOFLAGS=-race` (from the environment, and from `go
  env -w`'s file), `GOFLAGS=-buildvcs=false`, `GOAMD64=v3`, `GOFIPS140=latest`, and a `go`
  that fails any of the four calls that read the set-up; a later call with another Go
  set-up, or at a commit whose attempt has no `go-setup` recorded, is refused; a Go set-up
  changed during a run stops the runs, and that run's status says why (so it is not `exit
  0` and does not count); so does one changed during a run to a refused set-up
  (`GOAMD64=v3`), whose run log holds the refusal, and whose status names that log with no
  local path; one changed during a run that left no result stops the call before the
  next run; an untracked Go file hidden from `git status`, an ignored Go file (also listed
  before 6,000 other ignored files), a file marked assume-unchanged or skip-worktree, and
  a git that fails any of the three listings each make the tree not clean; a signal during
  a run stops it within seconds, the run stays cut off, and no later run starts; a whole
  call whose runs each count, but one of which ran on another machine set-up, fails; the
  fake `tools/assigntest.sh` refuses to run without `GOWORK=off`; a relative evidence
  folder, from the repository's root, works.
- `tools/test_assigntest.sh`: a TERM while the generator runs ends the script within
  seconds with 143, and leaves no replica or generator running; a good run shows the
  generator's `result:` line.
