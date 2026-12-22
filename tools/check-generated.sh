#!/usr/bin/env bash
# Checks that the committed Go code under api/ is exactly what buf generates from the
# .proto files: nothing changed, nothing missing, and no generated file left over from a
# .proto that no longer exists (buf generate never deletes files).
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

orphans=0
while IFS= read -r -d '' file; do
  proto="${file%_grpc.pb.go}"
  proto="${proto%.pb.go}.proto"
  if [ ! -f "$proto" ]; then
    echo "generated file without its .proto: $file" >&2
    orphans=$((orphans + 1))
  fi
done < <(find api -name '*.pb.go' -print0)
[ "$orphans" -eq 0 ] || exit 1

buf generate
git add -A api
git diff --cached --exit-code -- api
echo "generated code matches the .proto files"
