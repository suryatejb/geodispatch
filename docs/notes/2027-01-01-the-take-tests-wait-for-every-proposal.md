## 2027-01-01: the take tests wait for every proposal

An AI tool wrote this change and these notes, and I have not reviewed them.

### What failed

On CI, in PR #75's run on a04340d (GitHub Actions run 53158211668), in the step that
runs the replicas' tests with proposal batching off, `TestATakeIsBounded/by_count`
failed: "no take reached the bound of 256 (the largest held 185): the test did not reach
it". That test always runs its replica with batching on, whatever the step's mode. The
same step logged a log write and sync of 339 ms. The test came with #29, and main's CI
had passed on it (a2cf5fc).

The failure is the test's own check doing its job: the test must reach the bound, or it
proves nothing about it. So the question was why it did not reach it, and not whether to
loosen it.

### Why

`whileHeld` holds the replica's log sync, proposes every command from its own goroutine,
waits until a sync is held, sleeps 300 ms, and releases the sync. The test then expects
one take of 256 from the proposals that waited: 300 are proposed, 44 more than the bound.

The AI tool reproduced the failure by pinning the test to one CPU with the race detector
(`taskset -c 0 go test -race -count=10 -run '^TestATakeIsBounded$'`, on a2cf5fc): 4 of
10 runs failed, each with a largest take of 174.

Its first guess was that some goroutines had not started within the 300 ms. It made each
goroutine count itself just before it proposes, and the release wait until all had
(6526c66). That was not enough: in the same 10 runs, 4 still failed, with takes of 174
and 179. The cause was the take before the hold. Nothing stopped the first proposals
from arriving together, and the loop takes every proposal already waiting. So the first
take, the one that then waits in the held sync, could hold many of them. A first take of
more than 44 leaves fewer than 256 to wait after it; one of 126 leaves the 174 seen.
This is inferred from the numbers and the code, not observed directly.
`TestATakeWithARefusedProposal` already avoided it: it proposes one command, waits for
the held sync, and only then proposes the rest.

### The change

- `whileHeld` proposes the first command alone, waits until a sync is held, and only
  then starts the others. It then waits until each of those goroutines is about to
  propose, and gives them the same 300 ms to arrive before it releases the sync (f0d17de).
- `TestATakeWithARefusedProposal` also waits for its goroutines before its 300 ms.
- No check is changed: each test asserts what it did before, with the same bounds and
  sizes.

### How it is checked

- The same one-CPU runs on f0d17de, for `TestATakeIsBounded`,
  `TestATakeWithARefusedProposal` and `TestProposalsWaitingTogetherShareASync`, 10 times
  each: all passed, and every by-count run's largest take held 256 (by size: 2, its
  bound).
- The whole `internal/raftnode` package, in both batching modes: see the pull request.
- The known-bad input is a busy machine: one CPU and the race detector. The planted
  fault (`all-proposed-at-once`) brings back proposing every command at once, and each
  of its runs is 20 runs of `TestATakeIsBounded` pinned to one CPU. With every command
  proposed at once, 4 of 10 such runs failed (on a2cf5fc, and again on 6526c66), so each
  run of 20 is expected to fail while the fault is planted (anticipated, not yet
  encountered: the fault's own results are in the pull request).
  The unplanted code must pass the same 20 runs first.

### Not checked

- Whether a slower machine could still delay a goroutine between its count and its
  arrival by more than 300 ms. The window is a few instructions (the call into
  `Propose`, then a channel send); the 300 ms covers it with a wide margin on the
  machines seen so far. Anticipated, not yet encountered.
