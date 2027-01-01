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
  every whole call's attempt, at every commit, in the order they started (each attempt's
  folder has an `attempt-started` time), with how many of its 24 runs count and the
  target's verdict, the reported one marked.
- **No attempt from a refused call.** The attempt's folder used to be made before the
  lock and the checks, so a refused call could leave an empty one. It is now made just
  before its first run.
- **The tests can't reach the real evidence folder.** They put a `cmd.exe` that answers
  nothing first on `PATH`, so a call that loses `PHASE1_EVIDENCE` (a planted fault, say)
  stops at "not in WSL" rather than writing there.

### The known-bad inputs

- `bench/test_summarize_phase1.py`: a run whose memory figure came from the hook, or has
  none, does not count, in the summary and in `--check`; the attempts are listed in the
  order they started (one with no start first), with their counts and verdicts, the
  reported one marked.
- `bench/test_phase1.sh`: the memory hook without `PHASE1_EVIDENCE` is refused; without
  `PHASE1_EVIDENCE` outside WSL, nothing is written; runs whose memory figure came from
  the hook do not count; too little memory and the lock each stop a call and leave no
  attempt; a whole call at a second commit lists both attempts, the second marked.
