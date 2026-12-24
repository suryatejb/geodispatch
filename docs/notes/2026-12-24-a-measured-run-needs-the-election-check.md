# A measured run needs the election check (2026-12-24)

Issue: a measured assignment run could count as valid without anyone checking for an
election during it, and without the server's own times for the calls measured.

## What was wrong

`cmd/assignload` checks for an election by reading the replica's Raft term and whether it
leads, from `-metrics`, at both ends of the measured window. Before this change:

- assignd served neither gauge, so the check could not run against it. The load
  generator recorded that as `"raft_checks": "not served"` and still called the run
  valid (see the [load generator's notes](2026-12-23-an-assignment-load-generator.md)).
- A run without `-metrics` was valid too: no election check, and no server times.
- A run whose server reported no Assign times was valid.
- assignd also served no `geodispatch_server_info`, and the load generator's server watch
  refuses a server without it. So `-metrics` against assignd failed outright: no measured
  assignment run could have read the server at all.

## The rule now

I decided this: a measured run counts only if the election check ran and found no
unplanned election, and a server with no Assign times makes the run invalid. A run is now
invalid when:

- it ran without `-metrics` ("the election check did not run");
- the server serves neither Raft gauge (`"not served"`);
- either gauge was missing at one end of the window, or NaN (`"incomplete"`; already
  invalid before);
- the term or the leadership changed (already invalid before);
- the server's report has no Assign times, or none counted in the window.

These rules live in `cmd/assignload`, not in the shared server report's `Problems()`,
because indexd's load generator uses the same report, and indexd has no Raft.

## What assignd serves

- `geodispatch_server_info`, always 1, with labels: `server="assignd"`, the replica's ID,
  tick, election timeout in ticks (`election_ticks`, a setting since #40), lease-expiry
  interval, snapshot and kept-entry settings (as given; 0 means the
  default), the build's fault injection, GOMAXPROCS, the CPUs it may run on, the commit and
  the Go version. A result therefore records the replica it ran against, as read from the
  replica itself.
- `geodispatch_raft_term` and `geodispatch_raft_is_leader`, read from the replica at each
  scrape. A stopped replica serves NaN, which the load generator reports as a gap.

Each scrape asks the replica's loop for its state, once per gauge. The two reads can fall
on either side of a change, and either way the change shows at the window's end.

## How it is tested

- `TestInvalidBecause` (cmd/assignload): each reason alone makes a run invalid, and a run
  with none is valid.
- `TestMetricsServeTheRaftStateAndHowTheReplicaStarted` (cmd/assignd): three replicas, each
  with `-metrics`. Each serves its server info with the settings it was started with. One
  replica leads and the others follow, all in one term. The load generator's own server
  watch, run against replica 1 over five updates, finds the check done, no problem,
  replica 1's info and its UpdateVehicle times.
- Planted faults: the PR description lists them, and its evidence folder holds the
  output.
