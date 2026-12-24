## 2026-12-22: the server, changes after an automated review

An automated review of the server pull request found these, and they are fixed here:

- **Undecodable requests weren't counted.** gRPC decodes a request before any interceptor
  runs, so a request it can't decode (invalid UTF-8 in a string, corrupt bytes, over 4 MB)
  never reached the metrics. Calls are now timed by a stats handler, which sees every call
  from its arrival to its response, with the status code gRPC gave it. A test sends raw
  bytes with invalid UTF-8 and finds the call counted. The time now includes decoding and
  encoding, which the interceptor left out. The method label only takes the API's own
  names, so made-up names from a client can't add series.
- **An unknown `status_hint`** (proto3 enums accept any number) was taken as "not
  available", and the vehicle vanished from queries without anything being counted. It is
  now refused as `invalid_status`.
- **A missing position** is refused (`invalid_position`), now that the API can tell it from
  0, 0. So is a query without one.
- **Event times before the year 2000** are refused as `invalid_event_time`: a clock that was
  never set, or a default such as 1970.
- **If the index ever refused an update that the server's checks accepted,** the whole batch
  failed with `Internal`, after part of it was applied. Such an update is now rejected on
  its own with the index's reason. A fuzz test checks that it can't happen: anything the
  checks accept, the index accepts (1.6 million inputs in 20 seconds, no failure).
- **Buckets:** doubling buckets can't tell whether a p99 is under 20 ms, and the range in
  these notes was wrong (it ended at 1.6 s). The buckets are now 19% apart, from 50 µs to
  about 2.8 s, and 20 ms and 50 ms, the outline's targets, are bounds themselves.
- **Shutdown:**
  - `healthy.Shutdown()` was followed at once by the graceful stop, so no health check
    could see NOT_SERVING. `-shutdown-drain` now keeps answering for a set time first.
  - A stop that has to cut off calls exits with an error instead of "stopped".
  - A second SIGINT ends the process at once.
- **A bug the new shutdown test found:** an open health `Watch` stream counts as a call in
  progress. Graceful stop waited the full 10 seconds for it, cut it off, and exited with an
  error, so any client watching health turned every shutdown into a failure. Watch streams
  now end when the drain is over.
- **Labels:** the method label is the full method name in both metrics, so they can be
  joined. An enum value without a name becomes `unknown` instead of crashing the server.
- **Tests:**
  - every refused request is also timed with code `InvalidArgument`;
  - the default addresses are 127.0.0.1;
  - health shows NOT_SERVING while calls are still answered.
- **Smaller fixes:**
  - The default metrics port is 9095, not Prometheus's own 9090.
  - The gRPC listener is closed if the metrics one fails.
  - The `DROP_REASON_DUPLICATE` comment no longer claims that equal seqs mean the same update.

Answered rather than changed:

- **A call in progress finishing during shutdown** needs a call held open on purpose. The
  load generator's pull request adds fault injection that can do that, and tests it there.
- **The tests that send SIGTERM** are built only for Linux and macOS: Windows can't send it.
  CI and the local builds run on Linux, so they still run everywhere they did.
- **The handlers ignore their context.** A call takes microseconds under one lock, so
  checking for cancellation would cost more than it saves.
- **Whole requests are refused for:** a batch over 1,000; k outside 1 to 100; and, for
  queries, a missing or invalid position (`invalid_position`), which the list above left out.


