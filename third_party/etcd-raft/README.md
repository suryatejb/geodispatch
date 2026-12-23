# etcd Raft's message definitions

`raft.proto` is an unchanged copy of `raftpb/raft.proto` from the Go module
`go.etcd.io/raft/v3`, at the version go.mod names. The replicas' internal service
(`internal/raftnode/proto`) imports it, so that Raft's own message travels in its
own schema. No Go code is generated from it here: the module already has it.

`tools/check-vendored.sh` fails if the copy differs from the module's. When go.mod
moves to another version of etcd Raft, copy the file again.
