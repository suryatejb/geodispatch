#!/usr/bin/env bash
# Install the Go version named in go.mod, checked against the SHA-256 in tools/go.sha256.
#
#   bash tools/install-go.sh <directory>     Go ends up in <directory>/go/bin
#
# Moving to a new Go version means changing the go line in go.mod and adding the new
# archive's checksum, from https://go.dev/dl/, to tools/go.sha256.
set -euo pipefail

dest="${1:?usage: install-go.sh <directory>}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
sums="${GO_SHA256_FILE:-$root/tools/go.sha256}" # replaceable only to test a wrong checksum

version="$(awk '$1 == "go" { print $2; exit }' "$root/go.mod")"
[ -n "$version" ] || { echo "no go line in go.mod" >&2; exit 1; }
archive="go$version.linux-amd64.tar.gz"
sum="$(awk -v f="$archive" '$2 == f { print $1 }' "$sums")"
[ -n "$sum" ] || { echo "no checksum for $archive in $sums" >&2; exit 1; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
curl -sSfL --retry 3 -o "$tmp/$archive" "https://go.dev/dl/$archive"
echo "$sum  $tmp/$archive" | sha256sum -c --quiet - || {
  echo "checksum mismatch for $archive: not installing it" >&2
  exit 1
}
mkdir -p "$dest"
rm -rf "$dest/go"
tar -xzf "$tmp/$archive" -C "$dest"
GOTOOLCHAIN=local "$dest/go/bin/go" version
