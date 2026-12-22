#!/usr/bin/env bash
# Install the pinned developer tools into .tools/bin. CI and local builds use this same
# script, so both run the same versions.
#
#   bash tools/install-tools.sh                 every tool
#   bash tools/install-tools.sh buf gitleaks    only these
#
# Downloaded binaries are checked against the SHA-256 published with the release. Tools
# built with "go install" are checked by Go against its public checksum database.
set -euo pipefail

BUF_VERSION=1.76.0
BUF_SHA256=a5207dc47826c273d84ce310b803e802c44d5de7d00e999ab3f240905696a0b8
GOLANGCI_VERSION=2.16.0
GOLANGCI_SHA256=9bb2f6f4a1d527a30f4dbf185efcb6435e86578f3bef62eb0a476467ca15e758
GITLEAKS_VERSION=8.30.1
GITLEAKS_SHA256=551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb
ACTIONLINT_VERSION=1.7.12
ACTIONLINT_SHA256=8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8
PROTOC_GEN_GO_VERSION=v1.36.12
PROTOC_GEN_GO_GRPC_VERSION=v1.6.2
GOVULNCHECK_VERSION=v1.11.0

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
bin="$root/.tools/bin"
mkdir -p "$bin"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

fetch() { # url sha256 output-file
  curl -sSfL --retry 3 -o "$3" "$1"
  echo "$2  $3" | sha256sum -c --quiet -
}

install_one() {
  case "$1" in
    buf)
      fetch "https://github.com/bufbuild/buf/releases/download/v$BUF_VERSION/buf-Linux-x86_64" \
        "$BUF_SHA256" "$tmp/buf"
      install -m 0755 "$tmp/buf" "$bin/buf" ;;
    golangci-lint)
      fetch "https://github.com/golangci/golangci-lint/releases/download/v$GOLANGCI_VERSION/golangci-lint-$GOLANGCI_VERSION-linux-amd64.tar.gz" \
        "$GOLANGCI_SHA256" "$tmp/golangci.tgz"
      tar -xzf "$tmp/golangci.tgz" -C "$bin" --strip-components=1 \
        "golangci-lint-$GOLANGCI_VERSION-linux-amd64/golangci-lint" ;;
    gitleaks)
      fetch "https://github.com/gitleaks/gitleaks/releases/download/v$GITLEAKS_VERSION/gitleaks_${GITLEAKS_VERSION}_linux_x64.tar.gz" \
        "$GITLEAKS_SHA256" "$tmp/gitleaks.tgz"
      tar -xzf "$tmp/gitleaks.tgz" -C "$bin" gitleaks ;;
    actionlint)
      fetch "https://github.com/rhysd/actionlint/releases/download/v$ACTIONLINT_VERSION/actionlint_${ACTIONLINT_VERSION}_linux_amd64.tar.gz" \
        "$ACTIONLINT_SHA256" "$tmp/actionlint.tgz"
      tar -xzf "$tmp/actionlint.tgz" -C "$bin" actionlint ;;
    protoc-gen-go)
      GOBIN="$bin" go install "google.golang.org/protobuf/cmd/protoc-gen-go@$PROTOC_GEN_GO_VERSION" ;;
    protoc-gen-go-grpc)
      GOBIN="$bin" go install "google.golang.org/grpc/cmd/protoc-gen-go-grpc@$PROTOC_GEN_GO_GRPC_VERSION" ;;
    govulncheck)
      GOBIN="$bin" go install "golang.org/x/vuln/cmd/govulncheck@$GOVULNCHECK_VERSION" ;;
    *) echo "unknown tool: $1" >&2; return 1 ;;
  esac
  echo "installed $1"
}

if [ "$#" -eq 0 ]; then
  set -- buf golangci-lint gitleaks actionlint protoc-gen-go protoc-gen-go-grpc govulncheck
fi

# The tools don't depend on each other, so install them side by side.
pids=()
for tool in "$@"; do
  install_one "$tool" &
  pids+=("$!")
done
status=0
for pid in "${pids[@]}"; do
  wait "$pid" || status=1
done
exit "$status"
