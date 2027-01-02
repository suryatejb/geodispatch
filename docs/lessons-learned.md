# Lessons learned

Each problem or decision has a status: **Encountered**, **Caught before it happened**,
**Anticipated** (not yet encountered) or **Decision**.

**Phase 0**
- [Finding k vehicles is not a reason to stop searching](#finding-k-vehicles-is-not-a-reason-to-stop-searching)
- [The spatial library no longer needs a C compiler](#the-spatial-library-no-longer-needs-a-c-compiler)
- [A duplicate and a late update are not errors](#a-duplicate-and-a-late-update-are-not-errors)
- [Latency must be measured from when a request was due](#latency-must-be-measured-from-when-a-request-was-due)
- [A wait loop that waited for itself](#a-wait-loop-that-waited-for-itself)
- [A mutex profile blames whoever ends the wait](#a-mutex-profile-blames-whoever-ends-the-wait)
- [A wait for a free slot that outlived the run](#a-wait-for-a-free-slot-that-outlived-the-run)
- [Result files made every build look uncommitted](#result-files-made-every-build-look-uncommitted)
- [A call is timed just after its reply](#a-call-is-timed-just-after-its-reply)

**Phase 1**
- [A field a command does not use was never checked](#a-field-a-command-does-not-use-was-never-checked)
- [The test disk forgot too much](#the-test-disk-forgot-too-much)
- [The test disk also forgot too little](#the-test-disk-also-forgot-too-little)
- [A signal to the whole group stopped the watchdog too](#a-signal-to-the-whole-group-stopped-the-watchdog-too)
- [The replica synced its log for each message](#the-replica-synced-its-log-for-each-message)

[Who did what](#who-did-what) · [What I'd do next](#what-id-do-next)

## Phase 0

### Finding k vehicles is not a reason to stop searching

- **Status:** Caught before it happened.
- **Problem:** a nearest-k search over H3 cells that stops as soon as it has k vehicles
  returns wrong answers. With that bug planted on purpose, a search in New York returned a
  vehicle 1,337 m away although one was 1,140 m away.
- **Why it happens:** cells are visited in rings, but rings are not distances. A point near
  the edge of its cell is closer to much of the next cell than to the far side of its own.
- **How it was found:** it was expected from the geometry, so the tests were built to catch
  it: they compare the index with a brute-force search on random and crowded fleets, with
  query points on the corners and edges of cells.
- **Fix:** the search stops only when no unsearched cell can hold a closer vehicle. The
  bound is derived in the [engineering notes](notes/2026-12-20-phase-0-the-spatial-index.md#when-a-nearest-k-search-may-stop).
- **Prevention:** the brute-force comparison runs in CI on every push.
- **Who did what:** I chose H3, required a conservative bound with a safety margin, and
  required the planted-bug proof. An AI tool wrote the nearest-k search and its tests.
- **Takeaway:** "found enough" and "found the nearest" are different conditions. A simple,
  slow version of the same function is the best test for a clever, fast one.

### The spatial library no longer needs a C compiler

- **Status:** Encountered.
- **Problem:** the outline assumes that `h3-go` uses cgo, so that cross-compiling and CI
  need a C compiler. I set up the build around that.
- **Why it happened:** it was true for earlier versions. Version 4.6.0 is written in pure Go.
- **How it was found:** the module contains no C code for cgo, its changelog says so, and
  it builds with `CGO_ENABLED=0`.
- **Fix:** none needed. gcc stays, because Go's race detector uses it.
- **Prevention:** check an assumption about a dependency against the version being pinned.
- **Who did what:** the assumption and the choice of library were mine.
- **Takeaway:** this removes a planned complication: the services can be built as static
  binaries without a C toolchain.

### A duplicate and a late update are not errors

- **Status:** Decision.
- **Problem:** the first API version listed an update whose sequence number wasn't newer
  as a rejection, beside invalid ones. Retries and replays send such updates all the time,
  so alerts on rejections would fire on normal traffic.
- **Fix:** such updates are now dropped and counted separately, as `duplicate` or
  `out_of_order`. Rejections are kept for updates that are actually wrong. The change to
  the API is additive.
- **Prevention:** a test for each reason checks that exactly its own counter moves.
- **Who did what:** I decided that drops are not errors and set the rules to validate. An AI
  tool wrote the server code and its tests.
- **Takeaway:** a counter means something only if it separates the expected from the
  wrong.

### Latency must be measured from when a request was due

- **Status:** Caught before it happened.
- **Problem:** a load generator that measures from the moment it sends hides server stalls.
  In a run with a planted 200 ms pause every 5 seconds, p99 from the send time was 3.5 ms;
  from the scheduled time it was 155 ms, close to the 150 ms that arithmetic predicts.
- **Why it happens:** when the server stalls, requests in flight pile up to the generator's
  limit and it stops sending. The waiting requests leave late and come back quickly, so
  their own round trip looks fine. This happens only when that limit is hit; below it, both
  measures show the stall.
- **How it was found:** it is a known trap (coordinated omission), so the generator was
  built to record both measures, and the planted pause shows the difference.
- **Fix:** every request has a scheduled time, and latency starts there.
- **Prevention:** a run is valid only if the generator sent at least 99% of its scheduled
  requests before the stop time (the rule counts what was sent, not how late it went out;
  lateness shows in the latency from the scheduled time). A starved run is marked invalid.
- **Who did what:** I set the requirements: open loop, the 99% rule, and the pause proof. An
  AI tool wrote the load generator and its tests.
- **Takeaway:** a latency number is only as honest as the clock it starts from.

### A wait loop that waited for itself

- **Status:** Encountered.
- **Problem:** a local command started a test in the background and then waited for it with
  `while pgrep -f "tags long"; do sleep 2; done`. The test finished in about 21 seconds. The
  loop never ended, and about 8 minutes were lost before it was stopped.
- **Why it happened:** `pgrep -f` searches whole command lines. The loop ran inside
  `bash -c '...'`, whose own command line contains the text `tags long`, so the search
  always found the shell doing the waiting.
- **How it was found:** the command ran into its time limit, while the test's saved output
  showed that it had passed long before.
- **Fix:** the loop was stopped, and later commands use the shell's own `wait`, which waits
  for the processes that shell started.
- **Prevention:** wait for a process by its ID, never by searching for its name, and give
  every wait a time limit.
- **Who did what:** an AI tool wrote the loop, found the cause and stopped it. I asked for
  the lesson to be recorded.
- **Seen again (2026-12-22):** a `pkill -f "bench/baseline.sh"`, run from a shell whose own
  command line held that text, stopped that shell too. Later stops used the process IDs.
- **Takeaway:** a check that can match itself always finds something.

### A mutex profile blames whoever ends the wait

- **Status:** Encountered.
- **Problem:** with a planted reader holding the index's read lock for 50 ms every second,
  I expected Go's mutex profile to blame that reader. It charged it only 1.4 s of 25.2 s of
  waiting, and 23.8 s to updates releasing the lock.
- **Why it happens:** the profile charges each wait to the unlock that ends it. The slow
  reader ends one writer's wait per hold. Everything queued behind that writer is let go by
  the writers themselves.
- **How it was found:** I wrote down the expected result before the run, and the profile
  didn't match it. The expected time for the reader, 30 holds of about 47 ms, did match.
- **Fix:** none needed in the code. The notes say the profile shows where time is lost
  waiting, not who started the queue.
- **Prevention:** before changing the lock, I read the profile for which lock the waiting
  is on, not for which function to blame.
- **Who did what:** I required the planted-reader proof and the saved profile. An AI tool
  wrote the planted reader, ran it and explained the profile.
- **Takeaway:** a profile answers a narrower question than it seems to. Planting a known
  cause shows which question it answers.

### A wait for a free slot that outlived the run

- **Status:** Encountered.
- **Problem:** when the generator's in-flight limit was reached, it waited for a slot to
  come free with no time limit. Against a server that stopped answering, that wait lasted
  until a request's own 10 s deadline, past the end of the run.
- **Why it happens:** a slot comes back only when a reply does, or when a request gives up.
  The wait was written for a slow server, not for one that never answers.
- **How it was found:** a new test runs the generator against a server that never answers,
  and expects it to stop soon after the drain. It hung instead.
- **Fix:** the wait for a slot ends at the stop time, and the requests not sent count as
  unsent, with the time they had waited.
- **Prevention:** every wait in the generator has a limit tied to the run's own timeline,
  and the test with a server that never answers stays.
- **Who did what:** an automated review asked for tests of the run with a stalled server.
  An AI tool wrote the test, found the cause and fixed it.
- **Takeaway:** test against a server that never answers, not only a slow one.

### Result files made every build look uncommitted

- **Status:** Encountered.
- **Problem:** the baseline writes one result file per run into `bench/results/phase0`, and
  builds `indexd` again from the current commit before each run. From the second run on,
  every result recorded the server's commit as "with uncommitted changes". 21 of the first
  22 results carried that label, so none of them could show which code produced it.
- **Why it happens:** Go stamps a build with the commit and marks it modified when
  `git status` is not clean, and untracked files count. The run's own output made the tree
  dirty for the next build.
- **How it was found:** the summary script printed each run's commit next to its numbers,
  and all but the first carried the label.
- **Fix:** the results are written to a staging folder outside the repo while the runs go
  on, and copied in only after a full run. The script refuses to start on a tree that is
  not clean. Building from a fresh copy of the commit was tried first and dropped: that
  copy had no git history, so the build carried no commit at all. The 21 runs are kept in
  my evidence folder and used for nothing.
- **Prevention:** a measurement that records its commit must not write into the tree it
  measures, and the summary refuses a result whose commit is not clean.
- **Who did what:** an AI tool wrote the baseline script, noticed the labels, and changed
  where the results go.
- **Takeaway:** if a program writes into the repo it measures, the next build stops
  matching the commit it names.

### A call is timed just after its reply

- **Status:** Encountered.
- **Problem:** a server test failed once in CI: it found 0 timed calls where it had just
  made 1. It had passed many times before, with the same code.
- **Why it happens:** gRPC calls the server's stats handler, which times each call, just
  after it sends the reply. The client can receive the reply, and the test read the
  histogram, before the handler has recorded the call.
- **How it was found:** CI's race-detector job, on a commit that changed no Go code.
- **Fix:** the three tests that read the call-time histogram right after a call wait up to
  5 s for the call to appear, and still require the exact count. The two server tests then
  passed 300 runs in a row with the race detector (the output is in my evidence folder).
- **Prevention:** a test that reads what a server records about a call waits for it, with
  a deadline, instead of reading once.
- **Who did what:** an AI tool found the cause and wrote the fix.
- **Takeaway:** a reply arriving does not mean the server has finished with the call.

## Phase 1

### A field a command does not use was never checked

- **Status:** Encountered.
- **Problem:** the assignment state machine accepted a complete command whose vehicle ID,
  a field a complete does not use, was invalid UTF-8. It applied the command, but the log
  would hold something else: JSON replaces invalid UTF-8, so the entry decodes to a
  different command.
- **Why it happens:** validation checked the fields each kind uses, and nothing else. An
  unused field went into the log unchecked.
- **How it was found:** `FuzzApply` checks that every command that is not refused survives
  encoding and decoding, and it found this input. The second automated review then found
  the other half: the encoder wrote such a command without complaint, and the decoder,
  which accepts only the encoder's exact bytes, refused it. Once in the log, that entry
  would have stopped every replica that read it, again after every restart.
- **Fix:** each kind of command carries only its own fields; any other field set makes it
  invalid. Assignment IDs are now checked for UTF-8 and length too. The encoder refuses
  invalid UTF-8 in any field, so such a command is turned away before it is proposed, and
  `FuzzApply` now requires every command, refused or not, to be refused by the encoder or
  to survive the round trip. The failing input is kept in `internal/assign/testdata/fuzz`
  as a regression case.
- **Prevention:** what goes into a replicated log is validated whole, not field by field,
  and the encoder refuses whatever the decoder would.
- **Who did what:** an AI tool wrote the state machine and the fuzz target, and fixed the
  bug; an automated review found the encoder half. None of these choices were mine: they
  wait for my review.
- **Takeaway:** a log entry must decode to exactly what was applied, so check every field
  it carries.

### The test disk forgot too much

- **Status:** Caught before it happened.
- **Problem:** the write-ahead log's crash test passed with two planted faults that a
  real disk would expose: a base segment written in place instead of under a temporary
  name, and recovery that ignored which segment is the newest base.
- **Why it happens:** the test file system lost every directory change that had not been
  synced: a file created, renamed or removed without a directory sync was always gone
  after a crash. A journaling file system may instead write some of those changes out on
  its own, in order, so a half-written file can survive under its name.
- **How it was found:** each check of the log was shown failing on a planted fault, and
  these two did not fail.
- **Fix:** a crash now keeps a random prefix, in order, of the directory changes made
  since the last directory sync. Both faults then fail the crash test.
- **Prevention:** a fake that stands in for the disk must lose no more and no less than
  a real one may; a planted fault for every rule shows where it is too kind.
- **Who did what:** an AI tool wrote the log, the test file system and the faults, and
  found and fixed this. None of these choices were mine: they wait for my review.
- **Takeaway:** a crash test is only as good as its idea of what a crash leaves behind.

### The test disk also forgot too little

- **Status:** Caught before it happened.
- **Problem:** after the fix above, an automated review of the write-ahead log found
  three things a real machine does that the test file system did not. A killed process
  leaves its unsynced writes in the page cache, where `Open` read them and returned them
  as durable, although a power cut a moment later could still lose them. A torn write
  need not be a prefix: a disk may write the later blocks of a write and not the earlier
  ones, which the log then refused as damage, so a replica could fail to restart after
  an ordinary crash. And a crash could lose the log's whole directory, after which `Open`
  silently started an empty log. A second review found two more: after a failed fsync,
  Linux may keep the unwritten bytes in its cache marked as written, so a reopen in the
  same boot read them and a later sync "succeeded" without writing them; and a directory
  survived a power cut although the one above it was lost.
- **Why it happens:** the test file system modelled only power cuts, and a power cut
  that kept a prefix of each write. Every planted fault was checked against that model,
  so the faults could only show where the model was too kind, not what it left out.
- **How it was found:** two independent reviews of the pull request, each of which reads
  the diff and the outline and is told to look for defects.
- **Fix:** the test file system now tells a killed process from a power cut, zeroes
  random blocks of what was not synced, loses a directory that was never synced or whose
  parent was lost, and can fail a sync the way Linux does.
  The log writes each `Save` as one checksummed frame and treats a bad frame as torn
  only if no valid frame follows it; `Open` syncs what it read before it returns; a
  failed write is cut back; and a missing log is an error unless the replica is new.
  Each has a planted fault.
- **Prevention:** list what the machine can do (kill, power cut, torn blocks, lost
  directory entries, a failed fsync) before writing the fake, not only what the code
  under test does.
- **Who did what:** automated reviews found these; an AI tool wrote the fixes. None of
  these choices were mine: they wait for my review.
- **Takeaway:** a planted fault shows that a test sees a rule; it can't show that the
  test knows every way the world breaks it.

### A signal to the whole group stopped the watchdog too

- **Status:** Encountered.
- **Problem:** CI's end-to-end job failed once, on a commit that changed none of its
  files. In one case of `tools/test_e2e_assign.sh`, `tools/e2e_assign.sh` got SIGTERM from
  GNU timeout and should have stopped its run and exited. Instead it hung until timeout's
  `-k` killed it 30 s later, and the run went on.
- **Why it happens:** GNU timeout signals the command and then its whole process group.
  The script's watchdog, a background subshell, was in that group and did not keep the
  script's traps, so the same signal killed it. That signal's trap took the script out of
  its `wait` for the run at the same moment. The script's cleanup then waited for the
  watchdog, and that wait did not return until the run ended. The process trees showed
  the watchdog already reaped. How bash lost its exit is the AI tool's reading of the trees
  and traces, not shown: it did not trace bash itself.
- **How it was found:** the failure was not retried. The case was run on `main` with the
  signal moved through a range of delays, and 17 of 978 runs hung: 1 to 3 in 100 under
  load, with four runs at once on 4 CPUs. The process trees and a trace of the script
  showed each hung run stuck in the cleanup's wait for the watchdog.
- **Fix:** #67. The watchdog ignores TERM, INT, HUP and QUIT, and the script waits for
  the run only once it does. The cleanup wakes the watchdog through a FIFO instead of
  signalling it, and never waits for it twice. A new case sends the group signal to the
  watchdog directly, and it fails on `main`'s script. After the fix, five sweeps of 400 runs
  each, one on each version of the fix, the last on the merged commit, had no hang.
- **Prevention:** a helper process that a script starts is in the script's process
  group, so any signal to the group reaches it too. It must be ready for that signal, or
  be woken by something other than a signal.
- **Who did what:** an AI tool reproduced the failure, wrote the fix and its tests, and
  ran the sweeps; automated reviews refined the fix over four rounds. None of these
  choices were mine: they wait for my review.
- **Takeaway:** a flaky test in a script that stops processes is a race between signals;
  only a sweep of the signal's timing under load makes it show.

### The replica synced its log for each message

- **Status:** Encountered.
- **Problem:** in the Phase 1 measurement, commits took about 0.75 s at the median at 250
  assigns a second, and no rate had its assign p99 under the 500 ms limit (#90).
- **Why it happens:** the replica's loop took one event (a proposal, or one message from
  another replica), then handled the Ready it made, with its own log write and sync. So a
  leader synced for each take and for each acknowledgement that moved its commit index:
  in a probe at 500 commands a second, about 800 times a second, about 93% of its loop's
  time, while the entries waited about 0.7 s to commit.
- **How it was found:** trials from `main` showed a cliff between 150 and 250 assigns a
  second (a commit p50 of 3.0 ms, then 754 ms). A throwaway probe, three replicas in one
  process, showed the same cliff at 500 commands a second, and counters added to it
  counted the syncs, the proposals taken at a time and the entries waiting.
- **Fix:** #94. Before each Ready, the loop steps every message already waiting (at most
  the inbox's size), so that they share one log write and sync. In the probe, the median
  time from a Propose to its reply (after the entry is applied) at 500 commands a second
  fell from 708 ms to 7.8 ms (a probe, not a measurement).
- **Prevention:** a test holds a follower's log sync while 41 entries commit, then counts
  its syncs as it catches up: 2 with the fix, 82 or 83 without. It runs in CI, with
  batching on and off. The Phase 1 measurement is to be run again from `main`.
- **Who did what:** an AI tool found the cause, wrote the change, its test and its planted
  faults, ran the trials, probes and faults, and changed the notes and comments after
  automated reviews (which also prompted the planted fault for the limit). None of these
  choices were mine, and I have not reviewed them.
- **Takeaway:** batching proposals was not enough: every event that makes a Ready of its
  own costs a sync, and the messages between replicas were most of the events. Count the
  syncs for each command, not only how long one takes.

## Who did what

An AI tool wrote the code, tests and scripts of every pull request so far, and the first
drafts of these documents. From the first pull request of Phase 0 on, each was merged
after an automated review and a fixed merge gate (CI green, a check of the outline's
requirements, a planted fault for every new check, and an independent automated review),
without review by me. The outline says that the core distributed-systems code is written
by hand; the code that falls under that so far is listed in each pull request. In Phase
1, that is the assignment state machine (`internal/assign`) and the replication code: the
replica's write-ahead log (`internal/raftnode/wal`), the boot-ID marker that keeps it
closed after a failed write (`internal/raftnode/bootmark`), Raft's storage on the log,
the replica's loop, the transport between replicas and its snapshots and compaction
(`internal/raftnode`), and the replica's process (`cmd/assignd`). An AI tool wrote all of
them, and the fix to the replica's loop for a write waiting on a replica that installs a
snapshot (#28), the replica's measures of its commits and snapshots (`internal/raftnode`
and `cmd/assignd`, #30), the election timeout as a setting with its upper limit (#40 and
#50). It also wrote proposal batching with a switch to turn it off (`internal/raftnode`
and `cmd/assignd`, #29, merged on 2027-01-01), and the Phase 1 checks: the Porcupine
model (`check/linear`, #22), the TLA+ model (`spec/Assign.tla`, #23), the failure test and
its checks (`check/history`, #21, merged on 2027-01-01), and the Phase 1 measurement
scripts (#47). On 2027-01-01 it also changed the failure test in `cmd/assignd` so it can
run at production's timing, and wrote the failover runner, summary and charts (#75); it
fixed the set-up of the batching tests in `internal/raftnode` (#80); and it made the
failover measurement and wrote its results, charts and CI check (#82, merged on
2027-01-01). On 2027-01-02 it found the cause of the slow commits of the Phase 1
measurement and changed the replica's loop to step the messages waiting before each Ready
(`internal/raftnode`, #94). I decided on
2026-12-23 that these are not the outline's hand-written simulation harness, which belongs
to Phase 4. I decided on 2026-12-23 that each pull request's notes go in a dated file of
their own; an AI tool moved the earlier notes into `docs/notes/` and wrote the script
that checked the move, run once on the commit that made it and not kept on main. Whether
`internal/assign` is
kept as it is, although an AI tool wrote it, is still my decision to make.

## What I'd do next

- **Find out where the millisecond goes at light load.** The baseline suggests CPUs waking
  from idle, but that is not reproduced. Measuring wake-up times, or running once with
  the CPUs kept busy, would show how much of the 1.47 ms p99 belongs to the machine rather
  than the service.
- **Measure the garbage collector's pauses against p99.9,** as decision D8 says, once the
  services hold more state.
