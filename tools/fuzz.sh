#!/usr/bin/env bash
# Run every fuzz target for a fixed time each. Fails if there is no target to run, so a
# renamed or deleted target can't turn this into a check that tests nothing.
#
#   bash tools/fuzz.sh 30s                 every package
#   bash tools/fuzz.sh 30s ./internal/...  some of them
set -euo pipefail

time="${1:?usage: fuzz.sh <time per target> [packages]}"
shift
[ "$#" -gt 0 ] || set -- ./...

count=0
packages="$(go list "$@")"
for package in $packages; do
  # Listing first, so that a package whose tests don't build fails the run.
  listing="$(go test -list '^Fuzz' "$package")"
  targets="$(grep '^Fuzz' <<<"$listing" || true)"
  for target in $targets; do
    echo "== $package $target ($time)"
    go test -run '^$' -fuzz "^${target}\$" -fuzztime "$time" -parallel "${FUZZ_WORKERS:-4}" "$package"
    count=$((count + 1))
  done
done
if [ "$count" -eq 0 ]; then
  echo "no fuzz target found in: $*" >&2
  exit 1
fi
echo "fuzzed $count target(s)"
