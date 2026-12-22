#!/usr/bin/env bash
# Check the protobuf API for breaking changes against an earlier commit.
#
#   bash tools/check-breaking.sh <git-ref>      for example origin/main
#
# The check must not pass just because it had nothing to compare, so:
#   1. It first proves that buf can fail: it deletes a field from a copy of the current
#      API and requires buf to report that field.
#   2. If <git-ref> has an API, the real comparison runs.
#   3. If <git-ref> has no API, that is accepted only when none ever existed in its
#      history (a first version has nothing to break), and it prints a warning. If there
#      was one, the API was deleted or moved, and the check fails.
set -euo pipefail

ref="${1:?usage: check-breaking.sh <git-ref>}"
cd "$(dirname "${BASH_SOURCE[0]}")/.."
git rev-parse --verify --quiet "$ref^{commit}" >/dev/null || {
  echo "cannot find $ref, so there is nothing to compare with" >&2
  exit 1
}
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

mkdir "$tmp/bad"
cp -r buf.yaml api "$tmp/bad/"
sed -i '/int64 seq = 2;/d' "$tmp/bad/api/geodispatch/v1/location.proto"
if cmp -s api/geodispatch/v1/location.proto "$tmp/bad/api/geodispatch/v1/location.proto"; then
  echo "self-test: the known-bad edit changed nothing; update this script" >&2
  exit 1
fi
if buf breaking "$tmp/bad" --against . >"$tmp/out" 2>&1; then
  echo "self-test: buf accepted a deleted field" >&2
  exit 1
fi
grep -q 'Previously present field "2"' "$tmp/out" || {
  echo "self-test: buf failed for another reason:" >&2
  cat "$tmp/out" >&2
  exit 1
}
echo "self-test: buf reports a deleted field"

if [ -n "$(git ls-tree -r --name-only "$ref" -- api | grep '\.proto$' || true)" ]; then
  mkdir "$tmp/old"
  git archive "$ref" buf.yaml api | tar -x -C "$tmp/old"
  buf breaking . --against "$tmp/old"
  # buf takes its rules from the new buf.yaml, so a change could weaken them and pass. If
  # buf.yaml changed, the base's rules must pass too.
  if ! cmp -s buf.yaml "$tmp/old/buf.yaml"; then
    echo "buf.yaml differs from $ref: checking against $ref's rules as well"
    buf breaking . --against "$tmp/old" --config "$tmp/old/buf.yaml"
  fi
  echo "no breaking changes against $ref"
elif [ -n "$(git log --format=%h -1 "$ref" -- 'api/*.proto')" ]; then
  echo "$ref used to have an API under api/ and no longer does" >&2
  exit 1
else
  echo "::warning title=No API to compare with::$ref has never had one, so only the self-test ran"
fi
