## 2026-12-24: the largest entry, late or never

An AI tool wrote this change and these notes, and I have not reviewed them. I decided
the approach (my answer 5 of 2026-12-24): first make the test say whether the message
came late or never; if late, set the bound from the measured times with a margin, and
write down why; a run where the entry never arrives must still fail.

The open problem is [issue #43](https://github.com/suryatejb/geodispatch/issues/43).

### Why

`TestGRPCTransportCarriesTheLargestEntry` sends one message with an entry of the log's
largest size and waited 10 s for it. Under load (one CPU, six busy loops) it failed once
in 300 runs, at that wait, "not within 10 s"; the 299 passing runs took 4.9 to 11.3 s
each, setup included (`evidence/2026-12-23/flake-largest-loadv2-c185dd1-20261223T2228Z`;
the AI tool ran those 300 runs on my laptop, on commit c185dd1).
The test could not say whether the message was slow or lost. The transport sends each
message once: if its stream fails, the message is lost with it (Raft would send again,
but this test sends once), so a lost message is possible as well as a late one.

### What changed

The test still fails if the entry takes longer than 10 s (`largestBound`, the same 10 s),
but it keeps waiting up to a minute more, and says which happened:

- "the largest entry arrived late: after ..., over the 10s bound", with the time;
- "the largest entry never arrived: not within ...": never here means not within
  1 min 10 s, about six times the slowest passing run.

The time now runs from just before `Send`, so the copy `Send` makes of the message counts
against the bound: a little stricter than before, and not directly comparable with the
4.9 to 11.3 s above, which include the setup. A run that passes logs the time the entry
took, which `go test` shows only with `-v` (or `-json`). A failing run that never sees the
entry now takes 70 s instead of 10. After the entry arrives, the test waits as long
again, and a second more, and fails if a second copy has arrived by then: before, a
duplicate would have been reported as a message that never arrived.

Three planted faults: `receive-limit-default` takes away the receiver's raised message
limit, so the server refuses the message and it is lost with the stream (never);
`late-delivery` holds each message with entries for 11 s before sending it (late);
`sent-twice` sends each message with entries twice (a duplicate). The AI tool ran them,
three runs each, from a clean copy. On commit 89968d6 the first two were each caught in
3 of 3 runs (`evidence/2026-12-24/proofs-transport2-20261224T0623Z`); the run of all three
on the final commit is named in the pull request. A first fault that took away the
sender's raised limit instead was not caught: the test passed, because gRPC-go's default
send limit is already 2 GiB; only the receiver's default, 4 MiB, refuses a large message
(`evidence/2026-12-24/proofs-transport1-20261224T0610Z`). The sender's option
(`grpc.MaxCallSendMsgSize` in `grpctransport.go`) is left as it is: it states the limit
the receiver is given. It changes nothing for messages within `MaxMessage`, which is all
Raft sends; above it, the sender would refuse the message itself.

### Next

From main, the test is run under the same load as before, with `go test -v`, so that
each run's result and its "arrived after" line are kept. If the failures are late
arrivals, the bound is set from the measured times with a margin, in a pull request of
its own, with the reason here. If any is a lost
message, the bound stays, and the loss is the bug to find. Raising the bound weakens a
check, so the number chosen goes to me before it is merged.
