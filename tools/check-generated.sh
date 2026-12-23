#!/usr/bin/env bash
# Checks that the committed Go code generated from our .proto files is exactly what buf
# generates, for every module buf.yaml lists apart from the vendored etcd Raft messages
# (whose Go code is in etcd's Go module): nothing changed, nothing missing, nothing left
# over. Every buf.gen*.yaml template is run, and each module must be the input of one.
#
# The generated files are deleted first, so that a file no template makes any more (a
# plugin dropped, a filter added, or a .proto removed: buf generate never deletes files)
# shows up as a deletion. Generating must change nothing outside the modules either: a
# template whose output moved would leave the committed code stale and write fresh code
# elsewhere.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

vendored=third_party/etcd-raft
modules_out="$(buf config ls-modules)"
dirs=()
while IFS= read -r m; do
  [ -n "$m" ] && [ "$m" != "$vendored" ] && dirs+=("$m")
done <<<"$modules_out"
[ ${#dirs[@]} -gt 0 ] || { echo "buf.yaml lists no module to generate" >&2; exit 1; }
templates=(buf.gen*.yaml)
for m in "${dirs[@]}"; do
  grep -qxE "[[:space:]]*- directory: $m" "${templates[@]}" || {
    echo "module $m is the input of no buf.gen*.yaml template" >&2
    exit 1
  }
done
orphans=0
while IFS= read -r -d '' file; do
  proto="${file%_grpc.pb.go}"
  proto="${proto%.pb.go}.proto"
  if [ ! -f "$proto" ]; then
    echo "generated file without its .proto: $file" >&2
    orphans=$((orphans + 1))
  fi
done < <(find "${dirs[@]}" -name '*.pb.go' -print0)
[ "$orphans" -eq 0 ] || exit 1
if [ -n "$(find "$vendored" -name '*.pb.go' -print -quit)" ]; then
  echo "generated code under $vendored/: etcd's Go module already has it" >&2
  exit 1
fi

others=(.)
for m in "${dirs[@]}"; do others+=(":(exclude)$m"); done
before="$(git status --porcelain --untracked-files=all --ignored -- "${others[@]}")"
find "${dirs[@]}" -name '*.pb.go' -delete
for tpl in "${templates[@]}"; do
  buf generate --template "$tpl"
done
git add -A "${dirs[@]}"
git diff --cached --exit-code -- "${dirs[@]}"
after="$(git status --porcelain --untracked-files=all --ignored -- "${others[@]}")"
if [ "$before" != "$after" ]; then
  echo "generating changed files outside ${dirs[*]}:" >&2
  diff <(echo "$before") <(echo "$after") >&2 || true
  exit 1
fi
echo "generated code matches the .proto files"
