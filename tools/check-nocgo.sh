#!/usr/bin/env bash
# Fail if the code needs cgo. Two checks, because either alone can be fooled:
#   1. No dependency outside the standard library has cgo files. A package can carry a
#      cgo version and a pure Go version of the same code; a build without cgo then
#      quietly picks the pure Go one and passes. (The standard library does this itself,
#      for example in net, which is why it is left out.)
#   2. Everything, tests included, builds and vets with CGO_ENABLED=0.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

cgo="$(CGO_ENABLED=1 go list -deps -test -f '{{if and (not .Standard) .CgoFiles}}{{.ImportPath}}: {{join .CgoFiles " "}}{{end}}' ./...)"
if [ -n "$cgo" ]; then
  echo "packages with cgo files:" >&2
  echo "$cgo" >&2
  exit 1
fi
CGO_ENABLED=0 go build ./...
CGO_ENABLED=0 go vet ./...
echo "no cgo: no dependency has cgo files, and everything builds without cgo"
