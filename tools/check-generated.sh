#!/usr/bin/env bash
# Checks that the committed Go code generated from our .proto files is exactly what buf
# generates: under api/ (buf.gen.yaml) and internal/raftnode/proto/ (buf.gen.raftnode.yaml).
# Nothing changed, nothing missing, and no generated file left over from a .proto that no
# longer exists (buf generate never deletes files). The vendored etcd Raft messages have
# no generated code here: theirs is in etcd's Go module.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

dirs=(api internal/raftnode/proto)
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
if [ -n "$(find third_party -name '*.pb.go' -print -quit)" ]; then
  echo "generated code under third_party/: etcd's Go module already has it" >&2
  exit 1
fi

# Generating must change nothing outside those directories either: a template whose
# output moved would leave the committed code stale and write fresh code elsewhere.
others=(. ":(exclude)api" ":(exclude)internal/raftnode/proto")
before="$(git status --porcelain --untracked-files=all -- "${others[@]}")"
buf generate
buf generate --template buf.gen.raftnode.yaml
git add -A "${dirs[@]}"
git diff --cached --exit-code -- "${dirs[@]}"
after="$(git status --porcelain --untracked-files=all -- "${others[@]}")"
if [ "$before" != "$after" ]; then
  echo "generating changed files outside ${dirs[*]}:" >&2
  diff <(echo "$before") <(echo "$after") >&2 || true
  exit 1
fi
echo "generated code matches the .proto files"
