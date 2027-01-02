## 2027-01-02: the Phase 1 measurements after the commit-latency fix

An AI tool ran this measurement, wrote this change and these notes, and ran every check
listed here. I have not reviewed them. I asked for the Phase 1 measurements from `main`
on an otherwise idle machine. The first, at 51ca73f, found a commit taking about 0.75 s
([#90](https://github.com/suryatejb/geodispatch/issues/90)). After its fix
([#94](https://github.com/suryatejb/geodispatch/pull/94)) merged, the AI tool ran the same
measurement again and publishes it here in place of the first.

### The run

- `bench/phase1.sh`, the whole call (eight settings, three runs each), from a clean clone
  of `main` at 3ff4576, under the sleep check (VALID), with `/usr/bin/time -v`. It started
  at 04:10:34 UTC on 2027-01-02 and took 34 min 30 s. Its peak resident set size was
  about 2.2 GiB.
- Before it, WSL had 6,407 MiB of memory available and a load average of 0.30, and no
  test, fault run or other measurement was running in WSL. During it, the AI tool did
  light work on Windows only: git, GitHub issue comments and closes, CI watches, and
  editing notes.
- The rules were the ones written before the first measurement. None was changed.
- The results were copied out of the clone into the evidence folder as soon as the call
  ended, and committed from there unedited. The summary in `bench/results/phase1` is the
  one the runner wrote, and the check in CI makes it again from the run files.
- A first try, a minute earlier, stopped at the checkout before any run: the commit hash
  it was given had a typing error. Its evidence folder is marked as not a measurement.
  It left no run and no row in the list of attempts.

### What it found

With batching, the median commit fell from about 0.75 s to 6.7 ms at 250 assigns a second.
Every run there had its assign p99 under the 500 ms limit (34, 44 and 119 ms). At 500 a
second the three runs' p99s were 317 ms, 372 ms (a lower bound whose upper bound was
580 ms) and 871 ms. So the highest rate under the limit is 250 a second, and the Phase 1
target (500 a second) is still not met. The tail follows the snapshots: at every rate,
the runs' commit p99s rank in the same order as their snapshot p99s. Likely, not tested:
snapshots taken on the replica's loop cause the tail.

Without batching, no run counted at any rate. The leader's commits took 1.8 to 1.9 s at
the median at 250 a second, and it did not keep up. Before the fix, batching off counted
at 250 a second with a median commit of 0.91 s. #94 said numbers without batching after
it are not comparable with those before it. Why it is now slower is not known yet, and
an issue is opened for it.

### Decisions the AI tool made alone

- **Replace the first measurement, don't add beside it.** The results give the numbers of
  the code on `main`. The first measurement's numbers stay in the evidence and in git
  history, and the results' status paragraph and #90 say what it found.
- **Publish as it came out.** No run was repeated, and no rule was changed after the
  numbers were seen.
- **Widen the gap between the two panels** of the commit and assign latency charts
  (`wspace` 0.3 to 0.45). With a four-digit p99 axis, the p50 panel's end label ran into
  the p99 panel's tick labels. The AI tool looked at each chart after drawing it.

### The known-bad inputs

The check of the committed results (`bench/check_phase1_results.sh`) and summarize are
unchanged. Their planted faults, adapted to these results (the attempt's commit, its row
and start time, and the run each one edits), are to be run three times each on the
commit that merges, from a clean copy, with the known-good inputs; the pull request gives
the result.

### What it doesn't show

- Whether the snapshots cause the tail, and how much taking them off the loop would gain.
- Why batching off is now slower.
- One group on one machine: no network between replicas, CPUs shared with the generator,
  and the three logs on one disk.
