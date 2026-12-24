## 2026-12-24: an upper limit on the election timeout

An AI tool wrote this change and these notes, and ran the tests below; I have not
reviewed them. As I set it (block 13, answer 1): `Config.ElectionTicks` may be at most
100, `MaxElectionTicks`, and a replica refuses more with an error that says why.

- Why a limit: a failover waits for a follower's election timeout. A leader that is gone
  sends nothing, and a follower campaigns only once it has counted ElectionTicks to
  twice as many less one ticks since the leader's last message. So the time a failover
  takes grows with the setting: at `assignd`'s 100 ms tick, 100 ticks are a wait of
  about 10 to 20 s before a new leader is even sought, against the outline's target of
  a shard writable again within 2 s. The production default stays 10 ticks.
- The refusal: `ErrBadConfig`, with "ElectionTicks is N, over the most allowed, 100: a
  failover waits for a follower's election timeout, ElectionTicks to twice as many
  ticks, so the time it takes grows with it". `assignd -election-ticks` reaches it (the
  replica's own check), and its help text gives the range, 2 to 100.
- Tests: `TestStartRefusals` refuses 101 and 1,000 and checks the message;
  `TestStartAcceptsTheMostElectionTicks` starts a group of one at 100 ticks, which
  leads; `TestMaxElectionTicksIsTheOwnersLimit` pins 100; `cmd/assignd`'s
  `TestStartRefusesBadArguments` refuses `-election-ticks 101` with the same message.
- Planted faults, each run three times from a clean clone, are in the pull request's
  description.
