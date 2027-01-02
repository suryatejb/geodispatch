## 2027-01-01: the Phase 1 nits that matter

An AI tool wrote this change and these notes, and ran every test and check listed here;
the planted faults are still to be run. I have not reviewed them. I asked for
one pull request for the nits left in issues #72, #74, #79, #81, #83 and #84, with only
those that affect correctness, privacy or a reader's understanding. The AI tool chose
which those are. Its reasons are below.

### Fixed

- **The failover results check (#84, 4 and 5).** `bench/check_failover_results.sh` used
  `git diff`, which does not see a file that was never committed: a summary left
  untracked passed. It now uses `git status` on the results folder, so an untracked or
  deleted file fails it. It also requires `attempt-started`, and it compares the whole
  attempts list with what the committed records give, apart from the rows of other
  attempts, whose records are not committed. Before, only the reported row was compared,
  so a deleted start time, with the row's time set to "unknown", passed, and so did an
  edit to any other line.
- **The batching switch (#81, 1).** The fake test binary in `bench/test_failover.sh` now
  refuses to run when `GEODISPATCH_TEST_BATCH` is set. Before, only the runner's own
  check refused it, so a runner that set it on its own run line would have passed the
  test. After the second review, the fake also records every refusal, and the test fails
  at its end if there was one: a refused run could otherwise pass a case that expects
  failed runs (the second review found, from the test's code, that the case `cut` would
  have). That the test now fails is read from its code; the planted fault that sets the
  switch is to show it.
- **A test folder's list of attempts (#81, 4)** is no longer titled as the measurement's.
- **The notes of the failover runner and results (#81, 2 and 3; #84, 1 to 3):**
  - the known-bad list names the switches the tests unset and the `batchmode` case;
  - the rule revisions made after the first three reviews are dated as such;
  - the gaps between ticks are compared within each run: 23 to 35 ms, worked out again
    from the saved run output (the script and its output are kept with the evidence);
  - the stopped follower's first start ended before the leader's log was compacted past
    it, not before "the compaction", which goes on throughout;
  - the batch check is known to have run only for the replicas that reported. The
    replica that was never killed or restarted never reports, so its check is not known to
    have run.
    `docs/results.md` and `docs/fault-report.md` said "a passing run ran batched" and now
    say this too.
- **The failover charts' text (#84, 6).** No leak check of it had been recorded. After the
  fourth review, the AI tool's check (the script and its output are kept with the
  evidence) searches the charts' text chunks, the committed results they are drawn from
  (`bench/results/phase1-failover`) and `bench/plot_failover.py`, whose strings the charts
  draw, each for the Windows and WSL user and computer names (given to the script at run
  time, never written down), home, Windows and WSL paths, emails, WSL shares, dotted quads
  and runs of 12 or more digits. Nothing was found: the text chunks hold only
  Matplotlib's Software tag, the dotted quads are 127.0.0.1 in the script and the WSL
  kernel version in the results, and every run of 12 or more digits is in a decimal
  fraction. A known-bad run had every kind found: a file with one line for each, a script
  with a home path, and a chart with a planted text chunk; a decimal fraction and a URL
  were not flagged. The charts' pixels were not read: their labels come from the files
  searched. (The second and third reviews found the earlier versions narrower than the
  notes said: the Windows path pattern matched only doubled backslashes, the charts' text
  was not searched for quads or digits, and only the name search had a known-bad run.)
- **`tools/e2e_assign.sh`'s header (#72, 1)** names the range `E2E_TIMEOUT` must be in.
- **The Phase 1 runner (#83):**
  - a run that ended cleanly but that a check after it refused (its status starts
    `exit 0; `) is now reported as "the run does not count: <why>". Before, the summary
    said `tools/assigntest.sh` did not end cleanly, and then quoted "exit 0" (#83, 1);
  - the comment on the Go set-up check says it runs after every run that leaves a result,
    not after every run (#83, 2);
  - the runner's notes claimed that a later call's checks cover a run that left no result
    at the end of a call. They cover only a set-up that is still refused, or another
    set-up at the same commit and in the same folder. The notes now say so (#83, 3);
  - the notes' list of known-bad inputs now names two checks of the refused-set-up case:
    the run's log holds the refusal, and its status names that log with no local path
    (#83, 4);
  - the check for ignored files now also refuses the other files a Go build takes from a
    package's folder: C, C++, Objective-C, assembly, Fortran and SWIG sources and headers,
    and `.syso` objects, which are linked in as they are. New cases plant an ignored file
    of each of those 19 kinds (#83, 5). Not covered: libraries named in `#cgo` flags,
    files an `#include` names with another extension, and `//go:embed` targets. No Go file in the repository uses `//go:embed`, so an embedded
    ignored file would first need a committed change that git sees;
  - the case for a relative evidence folder could not fail: the tests call the runner from
    the repository's root, where the runner works from too. It is now called from
    `cmd/`, and the folder must be the one beside the clone, not inside it (#83, 5). The
    failover runner's case had the same gap, and its verdict and the failover notes said
    the folder is taken from where the script was called, which the runner does not do;
    after the third review, it is called from `cmd/` too, and both say the root.

### The known-bad inputs

- `bench/test_check_failover_results.sh` (new; CI runs it in the bench job): the
  committed failover results pass, and so do they with another attempt's row added. Each
  of these, committed in a throwaway clone, fails the check with its own message: the
  summary never committed, the summary edited, no `attempt-started` (with the reported
  row's start time made "unknown", which the case now requires of its change), a list
  that says it covers a test folder, the reported row unmarked or edited, a second
  unmarked row for the summary's commit, the list's text edited, and a row that is not
  another attempt's. Before, these cases were tried only by a script outside the
  repository.
- `bench/test_failover.sh`: the fake test binary refuses `GEODISPATCH_TEST_BATCH`, records
  each refusal, and the test fails at its end if any run was refused (read from the code;
  the planted fault is to show it); a relative evidence folder, with the runner called
  from `cmd/`, is taken from the repository's root.
- `bench/test_summarize_failover.py`: a test folder's list of attempts has its own title,
  and the default folder's keeps the measurement's.
- `bench/test_summarize_phase1.py`: a status `exit 0; <why>` is reported as "the run does
  not count: <why>", and a bare `exit 0;` still as a run that did not end cleanly.
- `bench/test_phase1.sh`: an ignored file of each kind a Go build takes, `.syso` among
  them, is not clean, and is named (a failure names each part that failed); a relative
  evidence folder, with the runner called from `cmd/`, is taken from the repository's
  root.
- 14 planted faults, to be run three times each on the commit that merges, from a clean
  copy (the pull request gives the result): the results check back on `git diff`; no
  `attempt-started` check; only the reported row compared; other attempts' rows kept; a
  looser pattern for them; a second row for the summary's commit let through; a runner
  that sets the batching switch on the test binary's line (the test must end with the
  fake's refusal); a test folder's list titled as the measurement's; a refused run
  reported as not ending cleanly; a bare `exit 0;` taken for a refusal; `.syso` files
  left out of the check; `.s` files left out of it; and a relative folder taken from the
  caller's folder, by the Phase 1 runner and by the failover runner.

### Left as they are

- **Line wrapping only** (#72, 2; #74; #81, 5; #84, 7): the rendered Markdown and the
  scripts' behaviour are the same.
- **An unused `label=` in `bench/plot_failover.py` (#84, 8):** it changes nothing a
  reader sees.
- **The leader's line on the wall clock (#79):** a clock step during a run could move
  the new leader's line against the other marks. A run counts only if its two clocks
  agree within 2 s, which bounds the error, and `docs/results.md` states that limit in its
  list of limits. Fixing it
  means changing the failure test's report, and the published numbers would not change
  until the failover is measured again.
- **The rest of #83, 5:** a signal between starting a run and recording its process ID
  (a window of one bash statement); INT and HUP untested (one trap handles all three, and
  TERM is tested); the copy into the repository not atomic (a call cut off there leaves a
  tree that is not clean, which the next call refuses: read from the code, not tried);
  the loose ISO-time pattern; and the wording of one comment. None changes a published
  number or what a reader is told.
- **Two checks without a known-bad input (#83, 5), recorded in #93:** the resume order
  after `attempt-started`, and the mixed row. Both feed the list of attempts a reader is
  shown, so they are not nits; they are left for #93 because the reported attempt has
  runs from one commit and machine set-up, so the mixed row reaches no published number.
  Whether the resume order could have changed the reported attempt's row is not known:
  #93's test is to show it.
