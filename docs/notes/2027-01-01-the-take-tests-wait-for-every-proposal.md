## 2027-01-01: the take tests wait for every proposal

An AI tool wrote this change and these notes, and I have not reviewed them.

### What failed

On CI, in PR #75's run on a04340d (GitHub Actions run 53158211668), in the step that
runs the replicas' tests with proposal batching off, `TestATakeIsBounded/by_count`
failed: "no take reached the bound of 256 (the largest held 185): the test did not reach
it". That test always runs its replica with batching on, whatever the step's mode. (The
"log write and sync took 339ms" logged beside it is the test's own hold of the sync, not
a slow disk.) The test came with #29, and main's CI had passed on it (a2cf5fc).

The failure is the test's own check doing its job: the test must reach the bound, or it
proves nothing about it. So the question was why it did not reach it, and not whether to
loosen it.

### Why

`whileHeld` held the replica's log sync, proposed every command from its own goroutine,
waited until a sync was held, slept 300 ms, and released the sync. The test then expects
one take of 256 from the proposals that waited: 300 are proposed, 44 more than the bound.

The AI tool reproduced the failure by pinning the test to one CPU with the race detector
(`taskset -c 0 go test -race -count=10 -p 1 -run '^TestATakeIsBounded$'
./internal/raftnode/`, on a2cf5fc): 4 of 10 runs failed, each with a largest take of 174.

Its first guess was that some goroutines had not started within the 300 ms. It made each
goroutine count itself just before it proposes, and the release wait until all had
(6526c66). That was not enough: in the same 10 runs, 4 still failed, with takes of 174
and 179. The cause was the take before the hold. Nothing stopped many proposals from
arriving before the loop first took one, and the loop takes every proposal already
waiting. So the first take, the one that then waits in the held sync, could hold most
of them, and too few were left to fill the next. The AI tool then had the test log
every take, in order. With every command proposed at once (the planted fault below, on
one CPU, 10 runs of the by-count case), the takes were [174 126] in 6 runs, [199 101] in
1, [256 44] in 1 and [1 256 43] in 2. In the 7 runs that started with neither 1 nor
256, the first take held most of the proposals, the second fell short of 256, and the
test failed. So in those runs the largest take, 174, was the first take, not the one
after the hold. On a2cf5fc and on CI only the largest take was logged (174, and 185), so
that it was the first take there is inferred, from the same mechanism and the same
number, not observed. `TestATakeWithARefusedProposal` already avoided this: it proposes one command,
waits for the held sync, and only then proposes the rest.

### The change

- `whileHeld` proposes the first command alone, waits until a sync is held, and only
  then starts the others. It then waits until each of those goroutines is about to
  propose, and gives them the same 300 ms to arrive before it releases the sync (f0d17de).
- `TestATakeWithARefusedProposal` also waits for its goroutines before its 300 ms, counted
  at the same point as in `whileHeld` (after the context is made, just before
  `Propose`). That was added so the two set-ups match, not for a failure seen in that
  test. (6526c66's message gives the first guess at the cause, which f0d17de replaced.)
- `TestATakeIsBounded` logs every take, in order, beside the largest.
- No check is changed: each test asserts what it did before, with the same bounds and
  sizes.

### How it is checked

- The one-CPU runs on f0d17de, for `TestATakeIsBounded`,
  `TestATakeWithARefusedProposal` and `TestProposalsWaitingTogetherShareASync`, 10 times
  each: all passed, and every by-count run's largest take held 256 (by size: 2, its
  bound). On 8d40f58, 10 one-CPU runs of the by-count case: every one took [1 256 43].
- The whole `internal/raftnode` package on f0d17de, with the race detector and `-p 2` on
  CPUs 0-7 (not pinned to one CPU): passed with batching on (305 s) and with it off
  (306 s).
- The known-bad input is one CPU with the race detector, where the goroutines run in an
  order that lets the first take gather many proposals. The planted fault
  (`all-proposed-at-once`) brings back proposing every command at once, and each of its
  runs is 20 runs of `TestATakeIsBounded` pinned to one CPU. With it, 7 of 10 one-CPU
  runs of the by-count case failed (above), so each run of 20 is expected to fail while
  the fault is planted (anticipated, not yet encountered: the fault's own results will
  be in the pull request). The unplanted
  code must pass the same 20 runs first.

### Not checked

- A goroutine delayed between its count and its arrival at the replica's channel by
  more than the 300 ms would miss the release. That step is a few calls (`Propose`'s
  two clock reads, a proposal and a channel made, the send). In the same CI step,
  `cmd/assignd`'s leader-killed test logged gaps of up to 582 ms between two ticks, for
  a cause the log does not show (the raftnode tests' own reported gaps there are their
  holds of the sync), so a stall that long on CI is possible. What each test can
  tolerate differs: the by-count case needs 256 of the 299 that wait, so 43 may be
  late; the follower test needs a take of 3 of 7, so 4 may be;
  `TestProposalsWaitingTogetherShareASync` and `TestATakeGoesToEachFollowerInOneAppend`
  allow at most 16 syncs or append messages, so a few late goroutines, each taken
  alone, may be; and `TestATakeWithARefusedProposal` needs all 15 that wait in one take,
  so a single late goroutine fails it. A failure of that kind is anticipated, not yet
  encountered. The one-CPU runs covered the three single-replica tests only; the two
  tests with three replicas ran only in the package runs and on CI.
