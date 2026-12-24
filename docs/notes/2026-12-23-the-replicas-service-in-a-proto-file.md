## 2026-12-23: the replicas' service in a .proto file

The replicas sent Raft's messages to each other through a gRPC service written by hand
in Go (a hand-made service description, with an empty reply). I asked for it to move
into a `.proto` file under an internal package, with buf's lint and breaking-change
checks, like the public API. An AI tool made the change; I have not reviewed it.

### What changed

- `internal/raftnode/proto/geodispatch/raftnode/v1/transport.proto`: the service
  `RaftService` with one client-streaming call, `Send(stream SendRequest) returns
  (SendResponse)`. Each `SendRequest` holds one Raft message (`raftpb.Message`). The Go
  code is generated beside it, from its own template (`buf.gen.raftnode.yaml`), since
  `buf.gen.yaml` writes under `api/`.
- **The wire changes.** The stream used to carry `raftpb.Message` itself and reply with
  `google.protobuf.Empty`; now each message is wrapped in a `SendRequest`, and the reply
  is `SendResponse`. buf's STANDARD lint requires a request and a response message of
  their own for each call, which keeps room to add fields later without changing the
  call. A replica of the old build and one of the new can't talk. Nothing is deployed,
  so nothing breaks; from now on the breaking check guards this service too.
- `third_party/etcd-raft/raft.proto`: an unchanged copy of etcd Raft's own message
  definitions, which the service imports. It is etcd's, so it is not linted; but it is
  what is inside each `SendRequest` on the wire, so it is checked for breaking changes
  like our own modules. `tools/check-vendored.sh` checks that it is the file in the
  etcd Raft module go.mod requires: when go.mod moves to a new etcd Raft version, the
  copy must follow, and the breaking check then fails if the new messages break the
  old ones. The Go code for those messages still comes from that module.
- The transport's Go code uses the generated service: the server embeds the generated
  "unimplemented" server, and drops a request without a message or with a message for
  another replica, as before. `MaxMessage` already had room for the wrapper's few bytes;
  the largest-entry test sends through it, and the largest-snapshot test (from part 5)
  now measures the message inside its `SendRequest`.

### The checks

- `buf lint` covers both modules of our own.
- `tools/check-breaking.sh` takes the modules from buf.yaml (`buf config ls-modules`)
  and compares each with the same module in the base commit, since buf can't compare a
  workspace of three modules with one of one. A module the base's buf.yaml lists that
  buf.yaml no longer does fails (deleted or moved), and so does a module with no
  self-test in the script. Each self-test deletes a field from a copy of the tree and
  requires buf to report it, by the same comparison the real check makes: against the
  base's copy of the module when it has one, and under the base's rules too when
  buf.yaml changed. A module the base doesn't have is accepted only if it never existed
  in its history. A shallow clone is refused, since the history may be missing.
- `tools/check-generated.sh` takes the modules from buf.yaml too, requires each (but the
  vendored one) to be the input of a `buf.gen*.yaml` template, deletes the generated
  files, runs every template, and fails on any difference, which includes a file no
  template makes any more, or on any file the generators change outside the modules
  (a template whose output moved).
- `tools/check-vendored.sh` compares the copy of `raft.proto` with the module's, after
  checking that a changed copy is refused by the same comparison, and requires the
  directory to hold only that file and its README.

### After the first review

An independent review found no blocker, three should-fix items and five nits. The
should-fix items: the etcd Raft messages, the part that is actually on the wire, were
left out of the breaking check while the comments said the service was safe across a
rolling upgrade; the list of modules was written in the script, so a module dropped
from buf.yaml or moved would never have been compared; and the self-test compared the
tree with a copy of itself, not the way the real comparison runs against the base
(with the base's rules), so it proved less than it claimed. All three are answered as
described above, as are four nits (shallow clones, outputs outside the two
directories, the vendored directory's contents, a test comment). The fifth nit, the
date of this entry, needs no change: the work was done on 2026-12-23, UTC.

### After the second review

A second review found no blocker, one should-fix item and five nits. The should-fix:
renaming a whole package, a common way to version a service (`v1` to `v2`), passed
the breaking check, although it changes every method's path, so old and new replicas
could no longer talk. `PACKAGE_NO_DELETE` is added to the breaking rules (it applies
to the public API too), with a self-test that renames the internal service's package.
The nits: check-generated now works from buf.yaml's modules and every template, and
deletes the generated files before it regenerates them; the vendored directory's
listing is sorted the same way in every locale; a self-test whose line the base lacks
fails instead of quietly testing less; the base's copy is checked to hold every file
(`git archive` obeys `export-ignore`); and four comments now say exactly what the code
does.

