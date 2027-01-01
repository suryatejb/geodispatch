## 2026-12-23: loopback addresses only, until TLS

I accepted having no TLS in Phase 1, on the condition that `assignd` refuses any
address beyond the machine while TLS is off. An AI tool made the change; I have not
reviewed it.

### The rule

- `assignd` starts only if `-listen` and every address in `-peers` is a loopback IP:
  in 127.x.x.x (also written IPv4-mapped, ::ffff:127.x.x.x), or ::1. It checks this
  after reading its arguments and before it touches its data directory, and exits
  with status 1, naming the address.
- A name is refused, `localhost` included, because a name can resolve to any address.
  So is the unspecified address (`::`, or its IPv4 form), which listens on every interface.
- Why: without TLS, anyone who can reach a replica's address can call its API, and Raft
  trusts every message it receives, so a forged message could change the group's
  state. On loopback only processes on the same machine can reach it.
- **TLS is required before any deployment on more than one machine**, and in fact
  before any deployment where the replicas don't share one network namespace: kind
  (one machine, but a pod each), EKS, or replicas on two hosts. Building it means mutual TLS between replicas and TLS for
  clients; the loopback rule is then lifted only when TLS is on.

### Tests

- `TestOnlyLoopbackAddresses`: 127.0.0.1, other 127.x.x.x addresses, ::1 and the
  IPv4-mapped loopback address are accepted. Refused, for `-listen` and for a peer,
  with the address named: the unspecified address in both forms, addresses just
  outside 127.x.x.x, private and link-local IPv4 addresses, IPv4-mapped forms of
  non-loopback addresses, `localhost`, a name, a documentation IPv6 address, a private
  (unique local) IPv6 address, an empty host, and link-local IPv6 addresses with and
  without a zone. Every address other than loopback is built from its bytes in the
  test rather than written, since the project keeps IP addresses out of its files (the
  leak scan enforces that only for IPv4).
- `TestNonLoopbackAddressIsRefused`: the process exits with 1 for a non-loopback
  `-listen` (IPv6 and IPv4), for a non-loopback peer, and for a non-loopback address of
  its own in `-peers` (where Raft listens), and has made neither its log nor its state
  directory (the boot-ID marker's lock is in the state directory, so the check runs
  before the marker; the planted fault rule-after-marker shows it).
- The help of `-listen` and `-peers` states the rule.

### The file systems the log refuses

My answer 9 accepted the refused list, to be documented. `assignd` runs on Linux only.
It refuses a data directory on any of these file systems, by the magic number
statfs(2) reports (`notLocal` in `cmd/assignd/mount_linux.go`):

| Kind | File systems | Why |
|---|---|---|
| Memory | tmpfs, ramfs | Nothing survives a power cut. |
| Network | NFS, SMB, CIFS, SMB2, 9P, AFS, kAFS, Coda | Syncing files and directories, and flock(2), don't follow a local disk's rules. |
| Cluster and parallel | Ceph, Lustre, GPFS, OCFS2, GFS2, OrangeFS, BeeGFS | The same. |
| User space and hypervisor shares | FUSE (virtiofs reports FUSE too), vboxsf | The same. |

It also refuses a log directory that is the root of a file system, where mkfs leaves
`lost+found`, which the log would refuse as a file it doesn't know. This also refuses,
conservatively, a directory bind-mounted from another file system and a btrfs
subvolume; a bind mount within one file system is accepted. Any other file system is
accepted: ext4, XFS and Btrfs, and also overlay. Overlay's layers are not checked: an
overlay whose upper layer is a tmpfs would be accepted and lose everything in a power
cut. That is a known gap.
`TestLogDirNotOnALocalDiskIsRefused` compares the code's list with a second copy of it
in the test, runs the refusal for every one of them, and the acceptance for ext4, XFS,
Btrfs and overlay. Nothing checks this table against the code; it was compared by hand
on 2026-12-23 (19 file systems).

