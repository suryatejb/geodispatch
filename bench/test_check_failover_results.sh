#!/usr/bin/env bash
# Tests of bench/check_failover_results.sh: the committed failover results as they are must
# pass, and each known-bad change to them, committed in a throwaway clone of the current
# commit, must fail with its message. Only the results folder's files are changed; no run
# is made.
#
#   bash bench/test_check_failover_results.sh
#
# Needs git and python3. Exits 1 if any case fails.
set -uo pipefail
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
fails=0
r=bench/results/phase1-failover
commit() { git -c user.email=test@example.invalid -c user.name=test commit -q "$@"; }

# case_ <name> <want> <change>: a fresh clone at the current commit, the change (a shell
# command, run from its root) committed if it changed anything, then the check; its output
# must hold <want> (grep -F), and it must fail unless <want> is the passing line.
case_() {
  local name=$1 want=$2 change=$3 dir="$work/$1" out code
  git clone -q "$repo" "$dir" || { echo "FAILED: $name: no clone"; fails=$((fails + 1)); return; }
  (
    cd "$dir" || exit 9
    git checkout -q "$(git -C "$repo" rev-parse HEAD)" && git switch -q -c test || exit 9
    eval "$change" || exit 9
    # -a commits the changes to tracked files and what the change staged, and adds no
    # untracked file (summary-not-committed leaves its summary untracked).
    { git diff --quiet HEAD || commit -am "$name"; } || exit 9
    out="$(bash bench/check_failover_results.sh 2>&1)"; code=$?
    echo "$out" > "$work/$name.txt"
    if [ "$want" = "the committed failover results check out" ]; then [ "$code" = 0 ]; else [ "$code" != 0 ]; fi &&
      grep -qF "$want" <<< "$out"
  )
  case $? in
    0) echo "ok: $name" ;;
    9) echo "FAILED: $name: the case could not be set up"; fails=$((fails + 1)) ;;
    *) echo "FAILED: $name"; cat "$work/$name.txt"; fails=$((fails + 1)) ;;
  esac
}

case_ as-committed "the committed failover results check out" true
# Another attempt's row (its records are not committed) is allowed.
case_ other-attempt-row "the committed failover results check out" \
  "echo '| 0123456789ab | 2027-01-01T17:00:00Z | 3 of 10 | not met |' >> $r/attempts.md"
# A summary that was never committed: summarize writes it again, and git status sees it.
case_ summary-not-committed "the committed failover summary is not what its run files give" \
  "git rm -q --cached $r/summary.md"
case_ summary-edited "the committed failover summary is not what its run files give" \
  "sed -i '1s/\$/ (edited)/' $r/summary.md"
case_ no-attempt-started "the failover results have no attempt-started" \
  "git rm -q $r/attempt-started && sed -i 's/| 2027-01-01T18:03:59Z |/| unknown |/' $r/attempts.md && grep -qF '| unknown |' $r/attempts.md"
case_ test-folder-list "the failover attempts list does not cover the default evidence folder" \
  "sed -i 's/These are the attempts recorded in the default evidence folder/These are the attempts recorded in a folder set by FAILOVER_EVIDENCE/' $r/attempts.md"
case_ reported-row-unmarked "the failover attempts list does not mark the summary's commit as the one reported" \
  "sed -i 's/ (reported here)//' $r/attempts.md"
case_ reported-row-edited "the failover attempts list's reported row is not what the committed records give" \
  "sed -i 's/| 10 of 10 | met |/| 10 of 10 | met, easily |/' $r/attempts.md"
case_ text-edited "the failover attempts list is not what the committed records give, apart from other attempts' rows" \
  "sed -i 's/in the order the attempts started/in any order/' $r/attempts.md"
# A second, unmarked row for the summary's own commit.
case_ reported-commit-twice "the failover attempts list has 2 rows for the summary's commit 708bc99a4376, not one" \
  "echo '| 708bc99a4376 | 2027-01-01T17:00:00Z | 3 of 10 | not met |' >> $r/attempts.md"
# A row that is not another attempt's (not a 12-digit commit alone) is not taken out.
case_ odd-row "the failover attempts list is not what the committed records give, apart from other attempts' rows" \
  "echo '| 0123456789ab odd | 2027-01-01T17:00:00Z | 3 of 10 | not met |' >> $r/attempts.md"

[ "$fails" = 0 ] || { echo "$fails case(s) failed"; exit 1; }
echo "all cases passed"
