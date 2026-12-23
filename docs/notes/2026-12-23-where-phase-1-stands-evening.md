## 2026-12-23: where Phase 1 stands, evening

An AI tool did this work while I was away, and I have not reviewed it. It covers two
blocks: the first ran from 16:55 UTC and stopped at about 19:40 UTC at the tool's usage
limit; the second began at 21:54 UTC. The AI tool wrote this entry, starting it in the
second block and adding to it as work merged.

### Merged since "where Phase 1 stands, day"

Each after automated review, without my review:

- **#31**, replica test ports below the ephemeral range.
- **#33**, the day's notes.
- **#34**, the lagging-snapshot test's 101 commands. The cause was not a command applied
  twice: the 101st is a second log entry made by the test's own retry, after a first try
  whose time ran out was still committed. The test now counts that.
- **#32**, the assignment load generator.
- **#35**, the nits the last reviews of #32 and #34 left open.
- **#23**, the TLA+ model of the assign protocol, with the settling step. Its last full
  review found that two claims in its notes were not backed by a run. A check of the
  model showed both were false: with the fencing token's check removed from complete,
  NoLostAck also breaks in `AssignTwoGroupsSettleOneRider.cfg`, where the one rider's
  stale complete ends its own next ride; and stale clients add states there. The notes
  now say what the runs show, and a new planted fault counts the second catch.

### Found

- **Why the failure test (#21) failed on the CI runner.** In both red runs, the test's
  own one-minute limit on each replica process killed replicas while the test was still
  running (a replica's last line came 59.9 s after it started). The limit is now five
  minutes, and a replica killed by its limit fails the test, saying so. With that, the
  test passed on the runner. What stays unexplained from those runs: replica loops
  that stalled for up to seconds under load, and backlogs in a replica's inbox.
- **A one-off failure of `TestAbandonedProposalsAreForgotten`** on #21's CI run. Its log
  shows the leader changing while a follower, cut off from that leader, had proposals
  waiting; the follower's forward then went to the new leader, over a link that was not
  cut, and was committed. The test cuts only the link to the first leader. 100 runs
  under load on my laptop, on #21's commit and on main, all passed, so the leader change
  is rare there. The fix, in its own pull request, cuts the follower's links to every
  other replica.
- **The transport test that sends its largest entry once** (a suspected flake): 500 runs
  under load ran into the test binary's time limit with no failure, and the number of
  runs completed was not recorded. That says nothing either way; it is to be run again
  so the count is recorded.

### Open

- **#21, the failure test** (draft): its CI is red on the one-off failure above, so it
  waits for that fix on main, then its planted faults and a last review.
- **#29, batching**: waits for #21 on main.
- **#25, using less of GitHub Actions**: its last review found a blocker.
- **#30, the replica metrics**: its last review's should-fix is fixed but not reviewed.

### The notes themselves

From this entry on, each pull request writes its notes in a dated file of its own in
`docs/notes/`, and `docs/engineering-notes.md` lists them. The earlier sections were moved
there word for word, with only relative links adjusted for the folder; a script rebuilds
the old file byte for byte from the moved files, as the proof that nothing was lost.

Not done: the Phase 1 measurements, which need batching, the metrics and the failure test
on main first.
