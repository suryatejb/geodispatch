#!/usr/bin/env bash
# The committed failover results (bench/results/phase1-failover) checked as CI checks them:
#   - every run counts and the target is judged (bench/summarize_failover.py exits 0);
#   - the committed summary is what the committed run files give (summarize writes it again,
#     and git must see no change in the folder, an untracked or deleted file included);
#   - the attempt's start time is committed (attempt-started);
#   - the list of attempts covers the default evidence folder, not one set for the script's
#     tests (FAILOVER_EVIDENCE), and is, line for line, what bench/summarize_failover.py
#     --attempts makes from the committed records, apart from the rows of other attempts
#     (those records are not committed): its title, its text, its table's head and its
#     reported row (the summary's commit, marked).
# Each failure prints a line starting "FAILED:". Run from the repository's root. The
# numbers quoted in docs/results.md and the charts are not checked here.
set -uo pipefail
r=bench/results/phase1-failover
python3 bench/summarize_failover.py "$r" > /dev/null ||
  { echo "FAILED: the committed failover runs do not all count, or the target is not judged"; exit 1; }
# git status, not git diff: it also sees a file that summarize wrote and that was never
# committed, and one that is deleted.
changed="$(git status --porcelain --untracked-files=all -- "$r")" ||
  { echo "FAILED: git status failed"; exit 1; }
[ -z "$changed" ] ||
  { echo "FAILED: the committed failover summary is not what its run files give:"; echo "$changed"; exit 1; }
[ -s "$r/attempt-started" ] ||
  { echo "FAILED: the failover results have no attempt-started (when the attempt began)"; exit 1; }
grep -qF "These are the attempts recorded in the default evidence folder" "$r/attempts.md" ||
  { echo "FAILED: the failover attempts list does not cover the default evidence folder"; exit 1; }
commit="$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["commit"][:12])' "$r/summary.json")"
row="$(grep -E "^\| $commit \(reported here\) \|" "$r/attempts.md")" ||
  { echo "FAILED: the failover attempts list does not mark the summary's commit as the one reported"; exit 1; }
# One row for the summary's commit: an unmarked second one would be taken out below as
# another attempt's row, but summarize makes one row per commit.
rows="$(grep -cE "^\| $commit( |\|)" "$r/attempts.md")"
[ "$rows" = 1 ] ||
  { echo "FAILED: the failover attempts list has $rows rows for the summary's commit $commit, not one"; exit 1; }
# The reported row made again from the committed records, in a records folder of their own
# named after the commit, as the runner's is.
tmp="$(mktemp -d)" || { echo "FAILED: no temporary folder"; exit 1; }
trap 'rm -rf "$tmp"' EXIT
if ! mkdir "$tmp/$commit" || ! cp -r "$r"/. "$tmp/$commit/" ||
  ! again="$(python3 bench/summarize_failover.py --attempts "$tmp" "$commit" default | grep -E "^\| $commit \(reported here\) \|")"; then
  echo "FAILED: the reported attempt could not be made again from the committed records"; exit 1
fi
[ "$row" = "$again" ] ||
  { echo "FAILED: the failover attempts list's reported row is not what the committed records give"; exit 1; }
# The whole list, with the rows of other attempts taken out, must be what the committed
# records alone give.
if ! whole="$(python3 bench/summarize_failover.py --attempts "$tmp" "$commit" default)"; then
  echo "FAILED: the attempts list could not be made again from the committed records"; exit 1
fi
kept="$(grep -vE '^\| [0-9a-f]{12} \|' "$r/attempts.md")"
[ "$kept" = "$whole" ] ||
  { echo "FAILED: the failover attempts list is not what the committed records give, apart from other attempts' rows"; exit 1; }
echo "the committed failover results check out"
