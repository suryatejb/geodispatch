## 2027-01-01: the Phase 1 nits

An AI tool wrote this change and these notes; I have not reviewed them. They are dated by
their last revision (UTC). Each item below was noticed by a verification review, none of
them a blocker, and each went into an issue for this cleanup.

### Issue #60: the stop reason for a p99 with no bound under the limit

`bench/summarize_phase1.py` stops the search for the highest rate at the first rate where
a run's assign p99 is not shown to be under the latency limit. For a p99 that is only a
lower bound, its reason named two causes: censored assigns over 0.9% of those measured,
or a reading at the histogram's top. Both leave no upper bound at all. A third case was
left out: an upper bound exists (the p99.9, with at most 0.9% censored), but it is not
under the limit. There the reason named a cause that had not happened. The reason now
names the cause the first such run shows: the two causes of no bound, as before, or "its
upper bound, the p99.9, was N ms". Tests cover all three: too many censored, a p99.9 at
the histogram's top, and a p99.9 not under the limit. The docstring of the figures now
says that `assign_p99_upper_ms` is an upper bound that need not be under the limit. The
numbers do not change, only the text.

### Issue #58: three slowed syncs

The comment on `TestAStalledFollowerKeepsTheLeader` now says, as the notes on the stalls
do, that three slowed syncs with no message between them could end the leadership; both
now label that "anticipated, not yet encountered", since no run has shown it. The third
point of the issue asked for a check of one table row against its saved CI log (run
51617148142): the AI tool compared them, and the log has the row's numbers (148 ms at the
40 ms tick in `TestContendedHistoryIsLinearizable`; 929 ms and 906 ms tick gaps and 902 ms
between messages in the two 900 ms cases of `TestAStalledFollowerKeepsTheLeader`), so the
row is unchanged.

### Issue #62: the linearizability notes

Run b4's pre-vote came 2.525 s after the second kill, not 2.52 s (the saved lines give
41.353884 and 43.879106). Two paragraphs and one item of the checks list are re-wrapped.
No claim changes.

### Left open

Issue #52 (a replica must keep ticking while it installs a snapshot) is a feature, not a
nit: it changes how `internal/raftnode` runs, and it gets its own pull request. Issue #53
(production's election timing from stalls measured on AWS) belongs to Phase 8.
