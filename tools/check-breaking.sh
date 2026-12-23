#!/usr/bin/env bash
# Check the protobuf modules for breaking changes against an earlier commit.
#
#   bash tools/check-breaking.sh <git-ref>      for example origin/main
#
# The modules are the ones buf.yaml lists (buf config ls-modules): the public API
# (api/), the replicas' internal service (internal/raftnode/proto/) and the etcd Raft
# messages it carries (third_party/etcd-raft/, an unchanged copy that
# tools/check-vendored.sh ties to the Go module: a new etcd Raft version that breaks
# them must fail here). Each module is compared on its own with the same module in
# <git-ref>, because buf can't compare workspaces with different numbers of modules.
#
# The check must not pass just because it had nothing to compare, so:
#   1. Every module must have a self-test below, and every module of <git-ref>'s
#      buf.yaml must still be listed: a module dropped, moved or renamed fails.
#   2. Each self-test deletes a field from a copy of the current tree and requires buf
#      to report it, comparing the same way the real check does: against <git-ref>'s
#      copy of the module when it has one (with its rules too, if buf.yaml changed),
#      or else against the current tree.
#   3. A module in <git-ref> is compared with it, with the current rules and, if
#      buf.yaml changed, with <git-ref>'s too (a change could weaken them).
#   4. A module not in <git-ref> is accepted only when it never existed in its history
#      (a first version has nothing to break), with a warning.
# A self-test whose line the base's copy lacks fails, rather than test less; a further
# self-test renames the internal service's package, which must be reported too.
set -euo pipefail

ref="${1:?usage: check-breaking.sh <git-ref>}"
cd "$(dirname "${BASH_SOURCE[0]}")/.."
git rev-parse --verify --quiet "$ref^{commit}" >/dev/null || {
  echo "cannot find $ref, so there is nothing to compare with" >&2
  exit 1
}
if [ "$(git rev-parse --is-shallow-repository)" = true ]; then
  echo "the clone is shallow: the history this check reads may be missing" >&2
  exit 1
fi
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# The self-test of each module: a file, a line to delete from it, the field number.
declare -A test_file test_line test_field
test_file[api]=api/geodispatch/v1/location.proto
test_line[api]='int64 seq = 2;'
test_field[api]=2
test_file[internal/raftnode/proto]=internal/raftnode/proto/geodispatch/raftnode/v1/transport.proto
test_line[internal/raftnode/proto]='raftpb.Message message = 1;'
test_field[internal/raftnode/proto]=1
test_file[third_party/etcd-raft]=third_party/etcd-raft/raft.proto
test_line[third_party/etcd-raft]='optional uint64      commit      = 8;'
test_field[third_party/etcd-raft]=8

modules_out="$(buf config ls-modules)"
mapfile -t modules <<<"$modules_out"
[ ${#modules[@]} -gt 0 ] && [ -n "${modules[0]}" ] || {
  echo "buf.yaml lists no modules" >&2
  exit 1
}
for m in "${modules[@]}"; do
  [ -n "${test_file[$m]:-}" ] || {
    echo "module $m has no self-test in this script; add one" >&2
    exit 1
  }
done

# The base: its buf.yaml and every module directory of ours that it has.
mkdir "$tmp/old"
tree="$(git ls-tree --name-only "$ref" -- buf.yaml)"
if [ -n "$tree" ]; then
  present=(buf.yaml)
  for m in "${modules[@]}"; do
    d="$(git ls-tree -d --name-only "$ref" -- "$m")"
    [ -z "$d" ] || present+=("$m")
  done
  git archive "$ref" "${present[@]}" | tar -x -C "$tmp/old"
  # git archive obeys the base's export-ignore attributes: every file must be there.
  want="$(git ls-tree -r --name-only "$ref" -- "${present[@]}" | LC_ALL=C sort)"
  got="$(cd "$tmp/old" && find . -type f | sed 's|^\./||' | LC_ALL=C sort)"
  if [ "$want" != "$got" ]; then
    echo "the copy of $ref is missing files (export-ignore?)" >&2
    exit 1
  fi
  old_out="$(cd "$tmp/old" && buf config ls-modules)"
  mapfile -t old_modules <<<"$old_out"
  for om in "${old_modules[@]}"; do
    [ -z "$om" ] && continue
    case " ${modules[*]} " in *" $om "*) ;; *)
      echo "$ref's buf.yaml has the module $om, which buf.yaml no longer lists: deleted or moved" >&2
      exit 1
      ;;
    esac
  done
fi
rules_changed=false
if [ -f "$tmp/old/buf.yaml" ] && ! cmp -s buf.yaml "$tmp/old/buf.yaml"; then
  rules_changed=true
fi

# in_base <module>: whether the base has the module's .proto files.
in_base() {
  local files
  files="$(git ls-tree -r --name-only "$ref" -- "$1")"
  grep -q '\.proto$' <<<"$files"
}

# compare <new root> <old root> <module> [<old buf.yaml>]: buf breaking on one module.
compare() {
  (cd "$1" && buf breaking "$3" --against "$2/$3" ${4:+--config "$4"})
}

# selftest <module>: a field deleted from a copy of the tree must be reported, by each
# comparison the real check makes for the module.
selftest() {
  local m="$1" file="${test_file[$1]}" against label
  rm -rf "$tmp/bad"
  mkdir "$tmp/bad"
  cp buf.yaml "$tmp/bad/"
  for d in "${modules[@]}"; do
    mkdir -p "$tmp/bad/$(dirname "$d")"
    cp -r "$d" "$tmp/bad/$(dirname "$d")/"
  done
  sed -i "/${test_line[$m]}/d" "$tmp/bad/$file"
  if cmp -s "$file" "$tmp/bad/$file"; then
    echo "self-test: the known-bad edit changed nothing in $file; update this script" >&2
    exit 1
  fi
  against="$PWD" label="the current tree"
  if in_base "$m"; then
    if ! grep -q "${test_line[$m]}" "$tmp/old/$file" 2>/dev/null; then
      echo "self-test: $ref's $file lacks the line the self-test deletes; update the self-test" >&2
      exit 1
    fi
    against="$tmp/old" label="$ref"
  fi
  local configs=("")
  if [ "$against" = "$tmp/old" ] && $rules_changed; then
    configs+=("$tmp/old/buf.yaml")
  fi
  local c rules
  for c in "${configs[@]}"; do
    rules=""
    [ -z "$c" ] || rules=", under the rules of $ref"
    if compare "$tmp/bad" "$against" "$m" "$c" >"$tmp/out" 2>&1; then
      echo "self-test: buf accepted a field deleted from $file$rules" >&2
      exit 1
    fi
    grep -q "Previously present field \"${test_field[$m]}\"" "$tmp/out" || {
      echo "self-test: buf failed for another reason:" >&2
      cat "$tmp/out" >&2
      exit 1
    }
    echo "self-test: buf reports a field deleted from $file, against $label$rules"
  done
}

for m in "${modules[@]}"; do
  selftest "$m"
done

# A package renamed (as when a service is versioned: v1/ moved to v2/, package v1 to v2)
# changes every method's path, so it must be reported too. Renamed in place, another
# rule already reports it ("File package changed"); moved, only PACKAGE_NO_DELETE does,
# so the self-test moves it. Compared with the current tree under the current rules.
rm -rf "$tmp/bad"
mkdir "$tmp/bad"
cp buf.yaml "$tmp/bad/"
for d in "${modules[@]}"; do
  mkdir -p "$tmp/bad/$(dirname "$d")"
  cp -r "$d" "$tmp/bad/$(dirname "$d")/"
done
pkgfile=internal/raftnode/proto/geodispatch/raftnode/v1/transport.proto
moved="${pkgfile/\/v1\//\/v2\/}"
mkdir -p "$(dirname "$tmp/bad/$moved")"
sed 's/^package geodispatch\.raftnode\.v1;/package geodispatch.raftnode.v2;/' "$pkgfile" >"$tmp/bad/$moved"
rm "$tmp/bad/$pkgfile"
if ! grep -q '^package geodispatch\.raftnode\.v2;' "$tmp/bad/$moved"; then
  echo "self-test: the package rename changed nothing in $pkgfile; update this script" >&2
  exit 1
fi
if compare "$tmp/bad" "$PWD" internal/raftnode/proto >"$tmp/out" 2>&1; then
  echo "self-test: buf accepted the package of $pkgfile renamed" >&2
  exit 1
fi
grep -q 'Previously present package "geodispatch.raftnode.v1"' "$tmp/out" || {
  echo "self-test: buf failed for another reason:" >&2
  cat "$tmp/out" >&2
  exit 1
}
echo "self-test: buf reports the package of $pkgfile renamed"

for m in "${modules[@]}"; do
  if in_base "$m"; then
    compare . "$tmp/old" "$m"
    if $rules_changed; then
      echo "buf.yaml differs from $ref: checking $m against $ref's rules as well"
      compare . "$tmp/old" "$m" "$tmp/old/buf.yaml"
    fi
    echo "$m: no breaking changes against $ref"
  else
    hist="$(git log --format=%h -1 "$ref" -- "$m/*.proto")"
    if [ -n "$hist" ]; then
      echo "$ref used to have protobuf files under $m/ and no longer does" >&2
      exit 1
    fi
    echo "::warning title=New module::$m is not in $ref and never was, so only its self-test ran"
  fi
done
