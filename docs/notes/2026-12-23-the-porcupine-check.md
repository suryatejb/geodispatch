## 2026-12-23: the Porcupine check

An AI tool wrote this, and I have not reviewed it.

The outline's linearizability check (section 7): "Porcupine on recorded histories", with
"a planted bug that skips the version check" as the known-bad input. It is
`TestContendedHistoryIsLinearizable` in `cmd/assignd/linear_test.go`, with the model in
`check/linear`. Porcupine is pinned at v1.3.1.

### The run

Three `assignd` processes on 127.0.0.1. Two vehicles are registered, and six riders,
three per vehicle, compete for them for about 9 s: each assigns at the version it last
saw, takes the version from a conflict and tries again with a new key, and completes
what it wins. After 1.5 s each replica in turn is killed (SIGKILL), restarted 1 s later,
and given 1.5 s before the next, so one of the kills is likely to hit the leader. Calls
in flight at a change of leader may be committed with no answer, and their retries are
answered as retries, which is what the model's retry rules are for. Some rounds also
send calls again on purpose: after every fourth round's assign, the same assign again,
which must come back marked as a retry; after every fourth round's complete, the same
complete again, and a complete with the token just used under a new key, which must be
refused as a stale token or a finished assignment. Every try of every call is recorded
with its start, end and result; a try that failed without a result is recorded as having
no result.

The run fails unless all of these hold: the history is linearizable; there was real
contention (at least 20 assignments and 20 conflicts); some try made after the first
kill could not reach its replica (UNAVAILABLE without the replica's own message; a
proposal the replica dropped is UNAVAILABLE too, but says so); the leader or the term
changed, as a client sees it: some try was answered by a running replica with "the
leader changed; the proposal's outcome is unknown" (a restarted follower that starts an
election changes the term too, so this shows a change, not that the leader was killed); at
least one answer was marked as a retry, and at least one complete was refused for a
stale token or a finished assignment; no NOT_FOUND came back; no rider stopped for lack
of an answer; and the run ended before a lease (30 s) could run out.

### The model

One vehicle, written from the outline's assign flow rather than from reading
`internal/assign`'s code; the same AI tool wrote both, so it is not an independent
reading of the outline:
whether it is registered, its version, whether it is assigned, its latest fencing token,
and the results of the idempotency keys that succeeded on it. An assign succeeds only on
an available vehicle at the version it names, raising the version and the token; a
complete succeeds only with the current token of an assigned vehicle, raising the
version; a key that succeeded returns its first result, marked as a retry. Histories are
split by vehicle.

### Tries with no result

A try with no result may have taken effect at any time after it started, or never. In
Porcupine it ends at the end of time, and each such try multiplies the orders it must
search. My first run had 347 of them; Porcupine did not finish in a minute, and the test
process reached 5 GB of memory. `linear.Merge` settles the tries that a later answer to
the same request accounts for (the same kind, vehicle, key, client, expected version and
token; a vehicle's registration tries by one client count as one request):

- The earlier tries are dropped. Dropping a try with no result can only make the check
  stricter: a history that is linearizable without it is linearizable with it, the try
  placed last, where it changes nothing checked.
- If the answer is a retried success (or STALE_SEQ for a registration) and the request
  had no success before, one of the dropped tries succeeded, between the first one's
  start and the answer's end. That success is put back as a call of its own over that
  time, and the answer stays as recorded, still checked as a retry.
- For CONFLICT, STALE_TOKEN and NOT_ACTIVE nothing is put back, and that is exact: no
  earlier try succeeded before the answer (it would have been a retried success), and
  in the model none can succeed after it, as long as the version it names is at most
  the vehicle's (versions only rise, and a refused token stays refused). An assign that
  names a version the vehicle has not reached yet, or a NOT_FOUND, would allow a later
  success, so dropping there could only cause a false failure, never hide one. The
  riders name only versions they were told, and the test fails on any NOT_FOUND.

Only tries never answered stay open. In three runs on the third review's answers
(about 2,700 calls each, 59 to 65 tries with no result), none were left after merging,
and 277 to 288 answers were retries, most of them the calls sent again on purpose; one
more run also counted 153 completes refused for a stale token or a finished assignment.
Before the calls sent again, the kills alone gave 1 to 5 retried answers a run. The
check itself took milliseconds, and the whole test process peaked at about 214 MB
(maximum resident set size from `/usr/bin/time -v`).

### Known-bad inputs

- The planted bug, run for real by the PR's fault run on its final commit (fault
  `version-check-skipped`, in a throwaway copy, never committed): in
  `internal/assign`, `if v.Status != Available || v.Version != c.ExpectedVersion {`
  becomes `if v.Status != Available {`, so an assign ignores the expected version.
  Porcupine must answer Illegal.
- Twelve hand-built illegal histories in `check/linear`'s tests, one per rule: a stale
  version accepted, two winners, an assigned vehicle assigned again, a token not raised,
  a conflict with no reason, a lost write, a retry with another result, a retry not
  marked, a key applied twice, a stale token accepted, a completed ride completed again,
  and a result from before the call that caused it.
- Merge must not hide a bad history: a retried success whose first try started after
  the vehicle was taken stays illegal.

### What it does not cover

- Leases are not modelled: a run must end before any lease runs out (30 s), and this
  one lasts about 9 s.
- Offline vehicles, renew, and assignment IDs are not modelled. The fencing token names
  an assignment of a vehicle as well.
- The run checks that the leader or the term changed, not that a kill caused it: a restarted
  replica can start an election and win it too. `assignd` on main logs no elections;
  the failure test, in its own pull request, adds those log lines and kills the leader
  on purpose.
- The `Merge` rule for refusals relies on the model's own rules, as noted above: if the
  real service let a refused key succeed later, the history would still be found
  illegal, because the model would refuse it at any point too.
- Keys are taken to belong to one vehicle, as this test uses them. The state machine
  keeps keys for the whole shard, so a history that reuses a key on another vehicle (as
  a gateway trying one candidate after another would) is outside this model.

### After the first review

The first review found that `Merge` assumed every try of a key carried the same
request, without checking it: a try at another expected version could have been folded
into a success it could not have made. Tries are now grouped by the whole request. The
answer of a settled request is kept as recorded instead of being rewritten, so its own
version and retry mark are still checked, and nothing is put back for a request that had
already succeeded. Registration now accepts STALE_SEQ, which an earlier try with no
result can cause. The riders are stopped in a cleanup when the test ends early, and a
Porcupine timeout is reported as a timeout.

### After the second review

The second review found that the single kill, of replica 1, often missed the leader:
the runs had no retried answers, so the retry rules were never tried on real data, and
the planted fault that stops marking retries was not caught. Each replica is now killed
and restarted in turn. It also asked for the planted bug to be run on the final commit
with the exact edit recorded (above). Smaller fixes: an illegal history is reported
before a lack of contention, and a failure to write the saved history fails the test.

### After the third review

The third review found the merge rules sound, and that the fault run on the second
review's commit still missed `retry-not-marked`: the kills in turn produce a few
retried answers, but an unmarked retry is illegal only if some rider saw the vehicle
taken between the first try's commit and the retried answer, and during a failover no
one gets an answer. So the riders now send some calls again on purpose (above): an
assign sent again after its success must be marked as a retry in every run. The same
calls give the history refusals for stale tokens and finished assignments, which before
came only from hand-built histories, and two planted faults now break the service's
idempotency lookup and its token check. Each planted fault now names the failure it
must cause ("not linearizable", for the faults in the service), so that a fault caught
for another reason is not counted. The test now fails if no try after the first kill
found its replica down (a first version, "no call failed", passed with the kills
removed, as the planted fault `kills-skipped` showed: tries also fail when a replica
drops a proposal, and before the replicas listen), if the run lasted as long as a
lease, on a NOT_FOUND, and when a rider stops early.

### After the fourth review

The fourth review found that nothing checked that the leader changed: the notes argued
it. A client can see it, because a proposal waiting on a running replica when the
leader or the term changes is answered "the leader changed; the proposal's outcome is
unknown", and the run now fails without one such answer after the first kill. A planted
fault in the replica, which leaves such proposals waiting until their deadline instead,
is caught by that. It found that invariant 6 had no illegal hand-built history of its
own: "a stale token accepted" is added, and the model fault that ignores tokens is now
aimed at it. And it asked that the retry and stale-token counts be required above zero,
that every planted fault name the failure it must cause, the hand-built ones and the
model's included, and that the NOT_ACTIVE rule get faults of its own (one in the model,
one in the service). Every planted fault now has to fail with its own message in each of
three separate runs, and a crash no longer counts as caught.

### After the fifth review

The fifth review found that the count checks came before the verdict: a planted fault
that Porcupine caught could stop the run on "0 calls answered as retries" or "no try
found a replica down" first, and so not fail for its own reason. The fault run on the
merge commit showed it, for four faults. The verdict now comes first, and the counts
after it. It also found that the leader-change check claimed too much: the answer it
counts comes when the leader or the term changes, and a restarted follower that starts
an election changes the term. The check and these notes now say "the leader or the
term".

