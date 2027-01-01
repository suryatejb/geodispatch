## 2026-12-23: an assignment load generator

An AI tool wrote this, and I have not reviewed it.

Phase 1 measures assignments per second, commit latency and snapshot time. `cmd/assignload`
sends the assignments, open loop, as `cmd/loadgen` sends updates and queries: the same
schedules (evenly spaced or Poisson, from a seed), the same dispatcher, recorder and
validity rules, latency from each request's scheduled time, and the same HDR log.

- Before the run it registers `-vehicles` vehicles (2,000 by default) as available, each
  retried until answered, each try with the next seq: an update retried with the same seq
  after the first was applied would be answered `STALE_SEQ`. Every vehicle, rider and key
  carries the run's ID, so that runs against the same group don't meet; a vehicle that
  already exists stops the run.
- Each scheduled request is one ride: an `Assign` of a free vehicle, at the version the
  generator last saw it at, to a new rider with a new idempotency key. Once it is
  answered OK, the ride is completed at once in the background (`Complete`, with its own
  key, retried with that key if the outcome is unknown), and the vehicle is free again at
  the version the complete answered with. A vehicle is in at most one ride at a time.
- Only the assign is measured. The completes are counted, with their rate in the
  measured window next to the assigns'; their server time is in the server's metrics, by
  method. Each ride is two commands to the group, and the completes are not bounded by
  `-max-in-flight`: they compete with the assigns, so the assign rate is half the
  command rate, and the server's commit time covers both. Each result says so in its
  `notes`.
- An assign that finds every vehicle in a ride is not sent and fails as
  `FailedPrecondition`; an assign refused (for example `CONFLICT`) fails as `Aborted`. A
  vehicle whose assign or complete failed or was refused leaves the free ones for good:
  its state is no longer what the generator knows.
- A run is valid only if the generator sent at least 99% of its schedule in the measured
  window, every measured assign was answered OK, no assign found every vehicle in a ride,
  every ride was completed, and every vehicle was free at the end. With `-metrics`, the
  replica's Raft term and whether it leads must also be the same at both ends of the
  window: a change means an election, and the run measured a failover, not the steady
  state. A gauge served at one end only, or read as NaN, makes that check incomplete,
  and the run invalid. A server that serves neither gauge leaves the check undone: the
  run can still be valid, and the result says so in `raft_checks` ("not served"). No
  `assignd` serves them yet (see below), so until then a valid run has had no election
  check.
- The server is read from the end of the warm-up to after the run's drain and its
  completes, so its window ends later than the generator's: an election just after the
  schedule's end still makes the run invalid. The result gives both read times.

`internal/loadgen`'s reader of the server's metrics now also reads, when served,
histograms without labels (`geodispatch_commit_duration_seconds` and
`geodispatch_snapshot_duration_seconds`) for the window, and gauges at both ends
(`geodispatch_raft_is_leader`, `geodispatch_raft_term`, `geodispatch_snapshot_bytes`);
each time gains its mean. `assignd` serves none of these on main yet: the measures are in
pull request #30, and the Raft gauges are to follow it. Until then a run against `assignd`
gives the generator's numbers only.

### How it is checked

- `TestRidesKeepEachVehicleInOneRide`: 400 rides on 4 vehicles, against a fake service
  that follows the API's description (not the service's code): seqs, versions, tokens,
  the vehicles' rides, and each key's first result replayed with `retried` set. It
  refuses an assign that expects another version or finds the vehicle in a ride. Every
  ride must be completed with no failure, all 4 vehicles free at the end, and all 800
  keys new. The fake holds the completes until an assign has found every vehicle in a
  ride, so that wait happens however the senders are scheduled.
- `TestRidesWithoutAFreeVehicle`, `TestRidesCountFailures` and `TestSetUpVehicles`: the
  assign not sent, each kind of failure counted with its vehicle kept out, an update
  retried after `Unavailable`, and a vehicle left from another run refused.
- `TestSetUpVehiclesAfterALostReply` and `TestRidesRetryACompleteWithItsKey`: an update
  or a complete applied whose answer was lost. The update is retried with the next seq;
  the complete with the same key, and the vehicle comes back at the version the replayed
  result gives, so its next assign is accepted. The second test also counts the completes
  only inside the window asked for, at both bounds (`CompletedBetween`), with the time
  between the two rides taken after the clock has moved past the first complete. That
  wait gives up after about 5 s and fails the test, so a complete time stored more than
  about 5 s ahead of the clock fails the test instead of hanging it. A time stored less
  far ahead only delays the wait; the window counts after it still fail the test if
  every complete is stored more than about 1 s ahead (a planted fault, every complete
  2 s ahead, is caught by them).
- `TestWatchServerReadsOtherHistogramsAndGauges`, `TestRaftChecks` and
  `TestWatchServerWithoutOtherMeasures`: only the window counted, with means; gauges at
  both ends; a new term alone and a lost leadership alone, each a problem with its own
  message; a term that reads NaN at the end (a stopped replica's) left out, and the
  check incomplete; and a server without these, such as `indexd`, reporting none of
  them, with the check "not served".
- `TestCheckRefusesBadSettings` and `TestInvalidBecause`: the settings a run can't use,
  and each reason a run is invalid, alone.
- `TestCompletesInWindow`: the completes counted from the end of the warm-up to the end
  of the run, and their rate over that window.
- Planted faults, each run three times from a clean clone, each run having to fail with
  the fault's message: listed with their results in the pull request's description.
- A short run by the AI tool against three local `assignd` replicas on the loopback
  address, from an uncommitted build, without `-metrics`: 100 assigns/s for 15 s, all
  1,500 rides completed, valid by the generator's rules only (no server times, no
  election check). It shows the parts work together, nothing more. The measurements
  themselves are made from committed builds and saved as evidence.

