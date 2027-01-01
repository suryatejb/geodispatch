## 2027-01-01: an end-to-end test of assignments in CI

An AI tool wrote this test and these notes; I have not reviewed them. They are dated by
their last revision (UTC). It drafted them in block 13, on 2026-12-24, and they waited
for `tools/assigntest.sh` (#47) to reach `main`.
I asked for it (block 13, answer 7): a short, bounded end-to-end test in CI that runs `assignload`
against a real `assignd` and checks that the run counts and that every check ran, with a
planted fault that breaks the server's Assign times.

### What it runs

`tools/e2e_assign.sh` makes one run with `tools/assigntest.sh`: a fresh three-replica
`assignd` group on the runner, built from the checkout, and `assignload` against its
leader. The run is short and fixed:
- 50 assigns a second, evenly spaced, for 15 s, of which 5 s are warm-up;
- 200 vehicles, at most 64 assigns in flight, seed 1.

It is a check that the pieces work together, not a measurement: its numbers are not
reported anywhere. Before the first push, the AI tool ran it from a clean copy on my
laptop (WSL 2, 16 CPUs): it passed ("the run counts, and every check ran") in 31 s, the
builds included, and left nothing running. On CI's runner, the real run passed on the
pull request's first commit too, although shellcheck failed there (CI's steps of this job
run even after an earlier one fails).

The replicas run at the test clusters' timing, 50 ticks of 40 ms, not production's 10
ticks of 100 ms. An election during the run makes it invalid, and the notes on the test
clusters' timing (#42's fix, #49) show stalls of up to 900 ms on CI's runners, more than
production's shortest wait of 800 ms. A test that fails when the runner stalls would be a
flaky test, so it runs at the timing the test clusters use against the worst stall seen.

CI's runners have four CPUs, so the replicas share them (CPUs 0-1, 2-3 and 0-1), and
`assignload` runs on 2-3. `tools/assigntest.sh` needs each replica on two CPUs of its
own list, with GOMAXPROCS 2.

### What it checks

`tools/e2e_check.py` reads the result and fails it on any of these, listing every one:
- not built from one clean commit, the checkout's, or built with fault injection;
- `assignload`'s verdict says invalid, or lists any reason;
- a run other than the one asked for, or replicas not at the test clusters' timing;
- each of `assignload`'s own checks, read again from the part of the result that
  records it, so that a check that did not run fails here even if the verdict says
  the run was valid:
  - the election check was done, the target led at both ends of the window, and the
    Raft term did not change;
  - the server reported its own Assign times, and commit times; `assignload` checks only
    that some Assign times were counted, so the checker also wants the server's count in
    the window to be at least 99% of the assigns `assignload` measured in it, and their
    mean above 0 (in a real run both counts were 500);
  - the generator sent at least 99% of what it scheduled, and measured some;
  - no assign was answered with an error, and none was censored, unfinished or unsent;
  - every ride was completed, no assign found every vehicle busy, no ride failed, and
    every vehicle was free at the end.

The run script runs in a session of its own, under a limit of 480 s. At the limit, or
when the script exits for any reason, a signal included, every process left in that
session is stopped: `tools/assigntest.sh` starts its processes under timeouts that each put
them in a process group of their own, so stopping one group would not reach them. They
get SIGTERM first, so that `tools/assigntest.sh`'s own EXIT trap stops its replicas and
removes its folders (one of them in /dev/shm), and SIGKILL after 10 s if any is left. The
script says so if processes of the run were still running when the run script ended.
A signal in the run's first moments, before the run's leader has written its session
down, waits up to 1 s for it and then takes the run's own PID, which is the session's ID
once the run has called `setsid`. One exception: if `tools/e2e_assign.sh` itself is
killed with SIGKILL, which no trap can catch, the run goes on until its own timeouts end
it, and the watchdog, no longer the script's child, stops nothing (the session's number
could by then be another's).

A flaky case, found on the way: the new case for a run stopped by a signal passed in one
trial and failed in the next, leaving the fake's process running. GNU `timeout`, at its
limit, sends SIGTERM to the command and then to its own process group, which holds the
command too. The likely cause, consistent with what the fixes changed: with no trap for
SIGTERM, a second signal could end the script before or during its EXIT trap, before it
stopped the run's session; where the script ended was not recorded. Under load, 6 of 12
runs of the script's test failed with the fake's process left running. Trapping the
signals so that they exit through the EXIT trap, with the cleanup ignoring further
signals, left 1 of 12; the likely gap left was a second signal between the first trap's
start and the cleanup's first line. Each signal trap now ignores further signals before it
exits, and 24 of 24 runs passed. That bounds the failure rate under about 12% (at 95%
confidence), which still includes 1 in 12, so these runs do not show the last gap closed.
A new case makes the second signal certain instead of lucky: it sends two signals, the
second while the script waits for the session to empty, and wants the cleanup to finish
(its own temporary folders removed) with the fake stopped. The gap between a trap's start
and the cleanup's first line is too short for a test to hit on purpose. The AI tool ran
these on my laptop, with the output saved in my evidence folder.

`tools/e2e_assign.sh` also fails if `tools/assigntest.sh` did not end cleanly (a replica
not running at the end, or not stopping cleanly), or if the run left no result or more
than one.

### Known-bad inputs

- `tools/test_e2e_check.py`: each check above refuses a made-up result built to fail it,
  including fields, and the parts of the result that hold them, written as null or left
  out, without an error that would stop it listing the other problems.
- `tools/test_e2e_assign.sh`: with a fake `tools/assigntest.sh`, a run that counts
  passes, says the run script was a fake, and prints no "Terminated" notice (the
  shell's report of the stopped watchdog, which would read like a failure in a log; it
  depends on timing, so this check catches it only in some runs); an invalid run, a
  valid result from a run script that failed, a run with no result, one with two
  results, a result with a valid verdict but the election check's record missing, a run
  past its limit, and a run stopped by SIGTERM or SIGQUIT, with the signal's usual exit
  status, or by two SIGTERMs (each of which must leave nothing running and let the
  fake's own EXIT trap remove its folder; after two, the script's own folders must be
  gone too), a keep directory that is not empty, and a limit that is not a whole number
  each fail; a signal before the run's leader has written its session down (a `ps` made
  slow for the test) must still stop the run; a run that leaves a process running is
  reported; and a watchdog whose script was killed with SIGKILL must stop nothing.
- Planted faults: the AI tool ran them, each three times in a clean copy, with the output
  saved in my evidence folder (not in the repository). On the pull request's first commit,
  all 9 were caught in 3 of 3 runs. For the one I asked for, the server not recording its
  Assign times, the saved output shows `assignload` marking the run invalid ("the server
  reported no Assign times: none of its Assign calls answered OK was counted in the
  window") and the checker refusing it on that and on its own reading. The others: the
  script running the replicas at production's timing (the checker refuses the server's
  tick and election ticks), ignoring `tools/assigntest.sh`'s exit status or accepting two
  results (the script's own test fails), and the checker skipping the Assign times, the
  election check, the server's timing, the ride failures or the commit (its own tests
  fail). The final commit's runs are listed in the pull request.
