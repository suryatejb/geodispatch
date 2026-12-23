## 2026-12-23: replica test ports below the ephemeral range

An AI tool wrote this, and I have not reviewed it.

Twice in one day, a replica test failed with "os: process already finished": a replica
had exited before the test killed it, about a second after it started. Once was in a
run of the Porcupine check that the AI tool made on my laptop with batching off
(`2026-12-23/lin-kills-after-258188d`), and once in CI's race job on pull request #29
(`TestThreeReplicas`). Neither run printed the replica's output, so the cause is not
shown. The likely one is the way the tests chose ports. `freeAddr` listened on port 0,
took the port the kernel gave, and closed it, for the replica to bind later. Port 0 is
served from the ephemeral range (32768 to 60999 on Linux by default), and outgoing
connections take their source ports from the same range. In the moment between the
close and the replica's bind, any connection on the machine, the tests' own gRPC
clients among them, can take that port; the replica then cannot listen, and exits at
once.

Now `freeAddr` picks a random port from 10,000 up to the start of the machine's
ephemeral range (read from `/proc/sys/net/ipv4/ip_local_port_range`), skipping any it
has handed out in this process and not yet taken back (it takes a port back when the
test that asked for it ends), checks that it can listen on it, and closes it. Below
the range, no outgoing connection takes a port, so only another listener can: some
other program on the machine binding that port in the moment between the check and the
replica's start (the ports of a group stay unbound from their choice until the replicas
bind them). On a
machine whose ephemeral range starts below 11,000, every replica test fails, on
purpose: the tests have no ports to use there, and a skipped test fails CI anyway. In
`TestThreeReplicas`, a kill sent to a replica that has already exited now fails with how
that replica exited and all it printed (in #29, the Porcupine check's kill prints the
replica's output), so if it happens again its cause is shown.

- `TestReplicaPortsAreBelowTheEphemeralRange`: 1,000 addresses from `freeAddr`, each
  port from 10,000 to just below the range, which the test reads itself (not through
  the function `freeAddr` uses), and no port twice.
- `TestReplicaPortsAreTakenBackWhenTheTestEnds`: a port asked for in a subtest is held
  while the subtest runs, and free again once it ends.
- Planted faults, each run three times from a clean clone, each run having to fail
  with the fault's message: `freeAddr` back on port 0, the range's end read in place
  of its start, the ports already handed out not skipped, and the ports never taken
  back. Their results are in the pull request's description.
- Not shown: that this was the cause of the two failures. If a replica exits early
  again, its output will say why.

