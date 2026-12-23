#!/usr/bin/env bash
# Check the protobuf APIs for breaking changes against an earlier commit.
#
#   bash tools/check-breaking.sh <git-ref>      for example origin/main
#
# buf.yaml names two modules of our own: the public API (api/) and the replicas'
# internal service (internal/raftnode/proto/). Each is compared on its own with the same
# module in <git-ref>, because buf can't compare workspaces with different numbers of
# modules. The vendored etcd Raft messages (third_party/etcd-raft/) are not ours to
# change; tools/check-vendored.sh checks them instead.
#
# The check must not pass just because it had nothing to compare, so:
#   1. It first proves that the comparison can fail: it deletes a field from a copy of
#      each module and requires buf to report it, the same way the real one runs.
#   2. A module in <git-ref> is compared with it.
#   3. A module not in <git-ref> is accepted only when it never existed in its history
#      (a first version has nothing to break), with a warning. If it did, the module
#      was deleted or moved, and the check fails.
set -euo pipefail

ref="${1:?usage: check-breaking.sh <git-ref>}"
cd "$(dirname "${BASH_SOURCE[0]}")/.."
git rev-parse --verify --quiet "$ref^{commit}" >/dev/null || {
  echo "cannot find $ref, so there is nothing to compare with" >&2
  exit 1
}
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# The modules of our own that buf.yaml names, and a field each self-test deletes.
modules=(api internal/raftnode/proto)

# compare <new root> <old root> <module> [<old buf.yaml>]: buf breaking on one module.
compare() {
  (cd "$1" && buf breaking "$3" --against "$2/$3" ${4:+--config "$4"})
}

# selftest <file> <line to delete> <field number>: the comparison must report the field.
selftest() {
  local m
  for m in "${modules[@]}"; do case "$1" in "$m"/*) break ;; esac; done
  rm -rf "$tmp/bad"
  mkdir "$tmp/bad"
  cp buf.yaml "$tmp/bad/"
  for d in "${modules[@]}" third_party/etcd-raft; do
    mkdir -p "$tmp/bad/$(dirname "$d")"
    cp -r "$d" "$tmp/bad/$(dirname "$d")/"
  done
  sed -i "/$2/d" "$tmp/bad/$1"
  if cmp -s "$1" "$tmp/bad/$1"; then
    echo "self-test: the known-bad edit changed nothing in $1; update this script" >&2
    exit 1
  fi
  if compare "$tmp/bad" "$PWD" "$m" >"$tmp/out" 2>&1; then
    echo "self-test: buf accepted a field deleted from $1" >&2
    exit 1
  fi
  grep -q "Previously present field \"$3\"" "$tmp/out" || {
    echo "self-test: buf failed for another reason:" >&2
    cat "$tmp/out" >&2
    exit 1
  }
  echo "self-test: buf reports a field deleted from $1"
}
selftest api/geodispatch/v1/location.proto 'int64 seq = 2;' 2
selftest internal/raftnode/proto/geodispatch/raftnode/v1/transport.proto 'raftpb.Message message = 1;' 1

mkdir "$tmp/old"
mapfile -t present < <(for d in "${modules[@]}" third_party/etcd-raft; do git ls-tree -d --name-only "$ref" -- "$d"; done)
if [ ${#present[@]} -gt 0 ]; then
  git archive "$ref" buf.yaml "${present[@]}" | tar -x -C "$tmp/old"
fi
for m in "${modules[@]}"; do
  if [ -n "$(git ls-tree -r --name-only "$ref" -- "$m" | grep '\.proto$' || true)" ]; then
    compare . "$tmp/old" "$m"
    # buf takes its rules from the new buf.yaml, so a change could weaken them and pass.
    # If buf.yaml changed, the base's rules must pass too.
    if ! cmp -s buf.yaml "$tmp/old/buf.yaml"; then
      echo "buf.yaml differs from $ref: checking $m against $ref's rules as well"
      compare . "$tmp/old" "$m" "$tmp/old/buf.yaml"
    fi
    echo "$m: no breaking changes against $ref"
  elif [ -n "$(git log --format=%h -1 "$ref" -- "$m/*.proto")" ]; then
    echo "$ref used to have protobuf files under $m/ and no longer does" >&2
    exit 1
  else
    echo "::warning title=New module::$m is not in $ref and never was, so only its self-test ran"
  fi
done
