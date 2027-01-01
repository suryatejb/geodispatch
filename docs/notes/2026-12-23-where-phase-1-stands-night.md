## 2026-12-23: where Phase 1 stands, night

An AI tool did this night's work while I was away, and I have not reviewed it.

Merged into main since "where Phase 1 stands, evening", each after automated review
without my review: three replicas as processes (#16, part 4), snapshots and compaction
(#17, part 5), and the loopback-only rule while there is no TLS (#20).

GitHub Actions has started no job since about 01:50 UTC: every run ends at once with a
notice that recent account payments failed or the spending limit needs raising. So no
pull request can pass the merge gate's first item, and nothing else was merged.

Open, not merged:

- **#18, the commit-email check.** Its fourth and last review round found one
  should-fix item, fixed afterwards; under my rule of at most four rounds it stays open
  with that finding listed.
- **#19, the internal replica service as a .proto** under buf lint and breaking-change
  checks. Its third review round found no blocker or should-fix item, and its planted
  faults were all caught; it waits only for CI.
- **#21, the failure test** (draft): kill the leader under load, measure write
  unavailability, check no acknowledged assignment is lost, and check a lagging replica
  catches up from a snapshot. In the only saved run of the test itself (not one of its
  planted known-bad runs), writes were unavailable for 283 ms (from the kill to the end
  of the first write started after it that was acknowledged with a result), and no
  acknowledged assignment was lost. That is one run of three replica processes on one
  laptop, not a distribution, and nothing of it ran on AWS.
- **#22, the Porcupine check** (draft): contended histories from three replica
  processes, each killed and restarted in turn, with calls sent again on purpose,
  checked against a model of a vehicle.
- **#23, the TLA+ model** (draft): TLC on the assign protocol. It found two rules the
  gateway needs, which were questions for me (answered below): a ride request must not
  end while one of its tries is still open, and must not be tried in another Raft group
  while its try in the first group may still succeed, because a group knows only its own
  keys.

Each of #21, #22 and #23 had its four review rounds; the fourth found should-fix items
in each, which are listed in the pull requests, so under my rule they stay open.

The leak-scan exceptions I approved are in the local leak scan, not in the repo: each
by exact fingerprint, expiring on 2027-03-23, with a test that a real secret in the
same file is still caught.

Not started: the Phase 1 measurements. They need a switch to turn batching off in the
replica, which is a design change for me to approve first. The outline's section 2
targets still wait for my approval.

Added later on 2026-12-23, after I answered the night's questions: GitHub Actions runs
again, because the repository is now public. #18 was merged after a fifth automated
review of only its last fix, an exception to my four-round rule that I approved. #19 was
brought up to date with main; it passed CI, and its planted faults were run again on
that commit and all caught. Both were merged after automated review; I did not review
either. I decided that the Phase 1 checks are not the hand-written simulation harness
(recorded in lessons-learned), and I approved the switch to turn batching off. I made
the two gateway rules TLC found Phase 2 requirements. To meet them, when a try's outcome
is unknown, the gateway settles it in that group with a definitive step for the same
idempotency key (for example a committed abort) before it tries another group. Later
entries record what follows.

