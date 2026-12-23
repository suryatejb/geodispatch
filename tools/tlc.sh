#!/bin/bash
# tlc.sh <jar> <config> [expect-violation <invariant>]: check spec/Assign.tla with TLC.
# The jar is TLA+ tools v1.7.4, checked against its SHA-256 before it runs. TLC runs
# with at most 2 GB of heap and 2 workers, for at most 30 minutes.
#
# Without "expect-violation", TLC must finish with no error. With it, TLC must stop on
# the named invariant: the run that shows a planted flaw is found.
set -euo pipefail
jar=$1 cfg=$2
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
timeout 1800 java -Xmx2g -XX:+UseParallelGC -jar "$jar" -workers 2 -metadir "$meta" -config "$cfg" Assign.tla
status=$?
set -e
if [ "${3:-}" = expect-violation ]; then
  # TLC exits with 12 when an invariant is violated.
  if [ $status -ne 12 ]; then
    echo "tlc.sh: TLC exited with $status; a violation of $4 was expected" >&2
    exit 1
  fi
  echo "tlc.sh: TLC found the planted flaw ($4 violated), as it must"
  exit 0
fi
if [ $status -ne 0 ]; then
  echo "tlc.sh: TLC exited with $status" >&2
  exit 1
fi
