## 2027-01-02: the Phase 1 measurements, and a target not met

An AI tool ran the measurements, wrote this change and these notes; I have not reviewed
them. The numbers and how they were made are in
[the results](../results.md#commit-latency-assignments-per-second-and-snapshot-time);
this entry records the run itself, what the AI tool decided, and what is not known yet.

### The run

- `bench/phase1.sh` from `main` at 51ca73f, in a fresh clone in WSL, started at
  23:57:56 UTC on 2027-01-01 and took 35 minutes (the maximum resident set size
  `/usr/bin/time -v` reported for the call was 2,372,260 kB). The sleep check (`tools/timed.sh`)
  said VALID. Before it, WSL had 6.4 GB available and a load average of 0.08; Windows had
  2.1 GB free.
- Not quite an idle machine: while it ran, the AI tool worked on Windows. It ran git
  commands, CI watches that poll once a minute, and, around 00:00 UTC (the third or fourth
  run), a two-second Python self-test of another pull request. It ran nothing in WSL.
- The script ended with exit 1, as it should when runs do not count: 12 of the 24 runs
  count. It copied the run files into its clone's `bench/results/phase1`, and the AI tool
  copied them from there into the evidence folder at once (rule change 6), then into this
  change unedited. `bench/summarize_phase1.py`, run again on them, gives the same summary
  byte for byte.

### What the numbers say

- With batching, the group answered every rate up to 1,000 assigns a second, but with a
  commit p50 of 0.75 s at 250 a second and an assign p99 of 0.98 s there, 1.55 s at 500 and
  1.80 s at 1,000. The latency limit (500 ms, provisional) rules out every rate, so the
  throughput figure is none, and the target, 500 a second under the limit, is not met.
  Phase 1 is not met.
- At 2,000 a second with batching, and at 500 a second and above without it, the runs ran
  out of free vehicles and did not count; the summary lists their latency. Without
  batching at 500 a second, the rides' completes timed out (7,946 to 8,000 times a run), so
  the vehicles were never freed.
- The two trial runs of 2026-12-24 (not measurements) had answered in 0.83 to 0.89 s at
  the median at 200 a second. So this latency was visible then, as the notes of that day
  anticipated for the rate without batching. The AI tool did not look into why before the
  runs.

### Looking for the cause (#90)

- Not the disk: a 4 KiB write plus `fsync` on the same ext4 virtual disk took 0.74 ms at
  the median and 1.43 ms at the most, in 100 tries (run by the AI tool after the
  measurement, in a scratch folder; not a measurement). No replica logged a log write and
  sync slower than a tick in any of the 24 runs (72 replica logs).
- Not a backlog: at 250 a second the answers kept pace with the sends from the first
  second.
- Snapshots stall the loop. Each replica takes one every 10,000 entries, on its loop. The
  state grows through a run, since every idempotency key and ended assignment is kept for
  a day by default, so the snapshots grow: 23 MB, 44 MB and 65 MB at the end of the 250,
  500 and 1,000 a second runs. The longest gaps between two ticks grow with them: 434 ms,
  573 ms, 784 ms, and 1.65 s at 2,000 a second. That explains part of the tail, not the
  median.
- The ~0.7 s at the median is not explained. The next step is a profile of a trial run. It
  is not a measurement and must not replace one: the numbers here stand until a fix is
  measured again from `main`.

### Decisions the AI tool made alone

- **The charts' layout.** Drawn from the real summary for the first time, the captions ran
  into the axis labels, the legend sat on a direct label, and the log-scale latency axis
  had one labelled tick. `bench/plot_phase1.py` now sizes each figure to its caption, puts
  one legend above both panels, and labels the log axis at 1, 2 and 5 times each power of
  ten. The numbers drawn are unchanged.
- **A check of the committed results in CI**, `bench/check_phase1_results.sh`, as the
  failover results have: the summary is written again from the run files (after removing
  it, so a failing summary cannot pass as unchanged) and must match, and the list of
  attempts must cover the default evidence folder and mark the summary's commit.
- **The README, the decisions and the results** now say that Phase 1 is measured and not
  met. They had said nothing of Phase 1 was measured.
- **The measurements are published as they came out.** No run was repeated, and no rule
  was changed after the numbers were seen.

### The known-bad inputs

Planted faults, each run three times on the commit that merges, from a clean copy:
- `bench/check_phase1_results.sh`:
  - a summary edited, and a summary never committed;
  - a summarize that crashes before writing;
  - a list of attempts from a test folder, and one whose reported row is not marked.

The charts' layout has no test (CI has no matplotlib); the AI tool looked at each chart
after drawing it.
