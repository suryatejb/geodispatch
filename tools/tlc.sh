#!/bin/bash
# tlc.sh <jar> <config> [expect-violation <invariant>]: check spec/Assign.tla with TLC.
# The jar is TLA+ tools v1.7.4, checked against its SHA-256 before it runs. TLC runs
# with at most 2 GB of heap and 2 workers, for at most 10 minutes (the CI job allows 15).
#
# Without "expect-violation", TLC must finish and report no error. With it, TLC must
# stop on the named invariant, and on that one: the run that shows a planted flaw is
# found for the reason it was planted.
set -euo pipefail
jar=$(realpath "$1") cfg=$2
want=""
if [ "${3:-}" = expect-violation ]; then
  want=${4:?expect-violation needs the invariant TLC must report}
fi
want_sha=936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88
got_sha=$(sha256sum "$jar" | cut -d' ' -f1)
if [ "$got_sha" != "$want_sha" ]; then
  echo "tlc.sh: $jar has SHA-256 $got_sha, not the pinned $want_sha" >&2
  exit 1
fi
cd "$(dirname "$0")/../spec"
meta=$(mktemp -d)
trap 'rm -rf "$meta"' EXIT
set +e
timeout 600 java -Xmx2g -XX:+UseParallelGC -jar "$jar" -workers 2 -metadir "$meta/states" -config "$cfg" Assign.tla | tee "$meta/out"
status=${PIPESTATUS[0]}
set -e
if [ -n "$want" ]; then
  # TLC exits with 12 when an invariant is violated; the message names which.
  if [ "$status" -ne 12 ] || ! grep -qF "Invariant $want is violated." "$meta/out"; then
    echo "tlc.sh: TLC exited with $status, without reporting $want violated; that violation was expected" >&2
    exit 1
  fi
  echo "tlc.sh: TLC found the planted flaw ($want violated), as it must"
  exit 0
fi
if [ "$status" -ne 0 ] || ! grep -qF "Model checking completed. No error has been found." "$meta/out"; then
  echo "tlc.sh: TLC exited with $status, or did not report finishing with no error" >&2
  exit 1
fi
