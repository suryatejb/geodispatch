## 2026-12-24: the largest entry, late or never

An AI tool wrote this change and these notes, and I have not reviewed them. I decided
the approach (my answer 5 of 2026-12-24): first make the test say whether the message
came late or never; if late, set the bound from the measured times with a margin, and
write down why; a run where the entry never arrives must still fail.

### Why

`TestGRPCTransportCarriesTheLargestEntry` sends one message with an entry of the log's
largest size and waited 10 s for it. Under load (one CPU, six busy loops) it failed once
in 300 runs, at that wait, "not within 10 s"; the 299 passing runs took 4.9 to 11.3 s
each, setup included (`evidence/2026-12-23/flake-largest-loadv2-c185dd1-20261223T2228Z`).
The test could not say whether the message was slow or lost. The transport sends each
message once: if its stream fails, the message is lost with it (Raft would send again,
but this test sends once), so a lost message is possible as well as a late one.

### What changed

The test still fails if the entry takes longer than 10 s (`largestBound`, unchanged),
but it keeps waiting up to a minute more, and says which happened:

- "the largest entry arrived late: after ..., over the 10s bound", with the time;
- "the largest entry never arrived: not within ...", after 1 min 10 s.

A run that passes logs the time the entry took. A failing run that never sees the entry
now takes 70 s instead of 10.

Two planted faults: `send-limit-default` takes away the sender's raised message limit,
so gRPC refuses the message at every try (never); `late-delivery` holds each message
with entries for 11 s before sending it (late).

### Next

From main, the test is run under the same load as before, with each run's result and
time kept. If the failures are late arrivals, the bound is set from the measured times
with a margin, in a pull request of its own, with the reason here. If any is a lost
message, the bound stays, and the loss is the bug to find.
