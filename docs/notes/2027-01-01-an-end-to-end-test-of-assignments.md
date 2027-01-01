## 2027-01-01: an end-to-end test of assignments in CI

An AI tool wrote this test and these notes; I have not reviewed them. It drafted them in
block 13, on 2026-12-24, and they waited for `tools/assigntest.sh` (#47) to reach `main`.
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
reported anywhere. On my laptop (WSL 2, 16 CPUs), the AI tool's run took 22 s, the
builds included, and left nothing running.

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
  - the server reported its own Assign times, and commit times;
  - the generator sent at least 99% of what it scheduled, and measured some;
  - no assign was answered with an error, and none was censored, unfinished or unsent;
  - every ride was completed, no assign found every vehicle busy, no ride failed, and
    every vehicle was free at the end.

`tools/e2e_assign.sh` also fails if `tools/assigntest.sh` did not end cleanly (a replica
not running at the end, or not stopping cleanly), or if the run left no result or more
than one.

### Known-bad inputs

- `tools/test_e2e_check.py`: each check above refuses a made-up result built to fail it.
- `tools/test_e2e_assign.sh`: with a fake `tools/assigntest.sh`, a run that counts
  passes, and an invalid run, a valid result from a run script that failed, a run with
  no result and one with two results each fail.
- Planted faults, each run three times on the final commit (the evidence is in my
  evidence folder):
  - the server stops recording its Assign times, as I asked: `assignload` marks the run
    invalid ("the server reported no Assign times") and the test fails;
  - the script runs the replicas at production's timing: the checker refuses the run
    (on the server's tick);
  - the script ignores `tools/assigntest.sh`'s exit status, or accepts two results: its
    own test fails;
  - the checker skips the Assign times, the election check, the server's timing, the
    ride failures or the commit: its own test fails.
