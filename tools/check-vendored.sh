#!/usr/bin/env bash
# Checks that third_party/etcd-raft/raft.proto is an unchanged copy of the raft.proto in
# the etcd Raft module that go.mod requires. The replicas' internal service imports it,
# and the Go code for its messages comes from that module, so the two must agree: a copy
# that differs would let buf's lint and breaking checks pass on messages that are not the
# ones on the wire.
#
# It first proves that it can fail: a copy with one line changed must be refused by the
# same comparison. The directory must hold only that file and its README, so that no
# other file joins the module unchecked.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

copy=third_party/etcd-raft/raft.proto
go mod download go.etcd.io/raft/v3
dir="$(go list -m -f '{{.Dir}}' go.etcd.io/raft/v3)"
[ -n "$dir" ] && [ -f "$dir/raftpb/raft.proto" ] || {
  echo "cannot find raft.proto in the etcd Raft module (go mod download?)" >&2
  exit 1
}
src="$dir/raftpb/raft.proto"

files="$(cd third_party/etcd-raft && find . -mindepth 1 | sort | tr '\n' ' ')"
if [ "$files" != "./README.md ./raft.proto " ]; then
  echo "third_party/etcd-raft must hold only README.md and raft.proto, not: $files" >&2
  exit 1
fi

# same <candidate>: whether the candidate is the module's raft.proto, byte for byte.
same() { cmp -s "$src" "$1"; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
sed '0,/^message /s//message X/' "$copy" > "$tmp/bad.proto"
if same "$tmp/bad.proto"; then
  echo "self-test: a changed copy matched the module's file; update this script" >&2
  exit 1
fi
echo "self-test: a changed copy is refused"

if ! same "$copy"; then
  echo "$copy differs from the etcd Raft module's raftpb/raft.proto ($(go list -m -f '{{.Version}}' go.etcd.io/raft/v3)):" >&2
  diff "$src" "$copy" >&2 || true
  exit 1
fi
echo "$copy is the etcd Raft module's raftpb/raft.proto, $(go list -m -f '{{.Version}}' go.etcd.io/raft/v3)"
