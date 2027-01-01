## 2027-01-01: blocks 16 and 17, #21's last review and a flaky end-to-end script

An AI tool wrote this, and I have not reviewed it. It covers two working blocks on
2027-01-01. Block 16 began at 04:38 UTC with no deadline. Block 17 began at 05:02 UTC on my
"continue", with a deadline of 09:32 UTC and a wrap-up from 09:02 UTC. The AI tool added
to this entry as the work went on.

### My decisions for block 16

- **Blocks without a deadline.** The AI tool works until a usage limit stops it, with no
  wrap-up. It rewrites its rolling summary after every merge and at least every 45
  minutes, pushes work in progress at least every 30 minutes, and has every run write its
  results to its own folder as it goes. At the start of the next block, it marks any
  unfinished run as invalid. Every other rule still applies, the sleep check included.
- **Issue #52 belongs to Phase 6.** The exception: if the Phase 1 snapshot measurements
  show that the install stall threatens the 2-second failover target, the notes say so,
  and #52 is done before Phase 1 is called done.
- **The order of work:**
  1. #21 (the failure test) to merge, with all its faults on the final commit and its
     final-diff review.
  2. #29 (batching).
  3. The Phase 1 measurements from `main`, their visuals and their sections of the
     results and the fault report.
  4. The check of each Phase 1 "done when" item.
  5. Phase 2, if Phase 1 is met.

### #21, the failure test

- The AI tool merged `main` into #21 and fixed its notes, which still described the 20 ms
  tick. It then ran all of its planted faults on 6726146, with the sleep check valid:
  - the main set, 48 of 48 caught, 3 of 3 runs each;
  - the diagnostics, 35 of 35 caught.

  CI was green.
- **The fourth final-diff review**, covering ed2590a..6726146 and run on my block 16 order,
  found no blockers and 4 should-fix items:
  - the load after the kill (7 s) left no room for a split vote or a stall as long as CI's
    worst;
  - two sentences credited the AI tool's choices to me;
  - a stated cause of the branch's red CI that the notes contradicted;
  - a stale 2 s in step 5.

  All four were answered in 04fb4b4:
  - the load now lasts two of the longest election timeouts, plus the worst stall, plus
    2 s (12.9 s);
  - the notes were corrected.

  One nit became issue #66: the failure test cannot run at production's election timing,
  which the Phase 1 failover numbers need.
- **CI on 04fb4b4 failed, in a job that commit does not touch:** the end-to-end script's
  own test hung once. By my flake rule the AI tool did not retry it. It stopped #21's
  fault runs, which could no longer be final, and fixed the flake in its own pull
  request, #67. #21 waits for #67 to be on `main`. It then takes in `main`, runs all of
  its faults again on the final commit, and gets its verification review. That is more
  than fits before this block's wrap-up.

### #67, the end-to-end script's watchdog

The cause, the fix and the evidence are in that pull request's notes file, which reaches
`main` when #67 merges.

In short, GNU timeout's signal to the script's process group killed the watchdog. It did
so at the moment the same signal's trap took the script out of its wait for the run. The
cleanup's wait for the watchdog then blocked until the run ended, and the run went on.

The AI tool reproduced the hang on `main`: 17 of 978 runs across four sweeps of the
signal's timing. Traces showed where the script stopped. Three full reviews shaped the
fix:
- **The first review** found that the watchdog could still die in the microseconds before
  its own trap ran, and that its SIGKILL could hit a reused PID.
- **The second review** found a signal between the watchdog's fork and the line that
  records it, and a check left without a planted fault.
- **The third and fourth reviews** found narrower windows in how the wake and the
  timed-out path were ordered, a watchdog wait that failed open, and notes that stated
  runs before they had been made.
- **The final design:** the watchdog ignores the signals before the script waits, it is
  woken through a FIFO rather than signalled, and it is never waited for twice.

On the fix's versions, the same sweep that hung 5 of 400 runs on `main` hung none of 400
on each of four commits. CI was green on each. #67 is still open: its last review's
findings are answered in 398b499. Its planted faults on that commit (about 42 minutes)
did not fit before this block's wrap-up, and its verification review follows them in the
next block.

### #29, batching

Batching cannot be pushed while #21 is not on `main`, since every PR starts from the latest
`main` and none is stacked. Locally, the AI tool has done this much:
- merged #21's branch into it;
- fixed what the merge broke: a test helper that gave no election timeout, which `main`
  made required, a gofmt alignment and an unused return value;
- added a test that a dropped batch counts each of its proposals;
- ran a trial of its 15 planted faults on f8b358c: all caught, 3 of 3 runs each, sleep
  check valid. This was a trial, not gate evidence, because the branch will change when
  it takes in `main`.

### Phase 1's "done when"

Not checked in these blocks. The failure test (#21) and batching (#29) are not merged, and
the measurements have not started. Phase 1 is not met, and Phase 2 has not started.

### Slips

- #29's merge commit was made with a plain `git commit` instead of the commit script that
  scans for leaks; the scan ran on it afterwards and was clean.
- A file over 300 lines was edited before its backup was taken; the backup came from git,
  and only one line had changed.
- Two CI waits on #67 were no-ops: one queried before the run existed, and one ran `gh`
  outside the repository. The third waited on the run by its ID.
- A few log times in block 17 were estimates, not read from the clock; the rest were
  read from `date -u`.
