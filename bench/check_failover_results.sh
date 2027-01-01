#!/usr/bin/env bash
# The committed failover results (bench/results/phase1-failover) checked as CI checks them:
#   - every run counts and the target is judged (bench/summarize_failover.py exits 0);
#   - the committed summary is what the committed run files give (summarize writes it again,
#     and git must see no change);
#   - the list of attempts covers the default evidence folder, not one set for the script's
#     tests (FAILOVER_EVIDENCE), and its reported row (the summary's commit, marked) is the
#     row bench/summarize_failover.py --attempts makes from the committed records.
# Each failure prints a line starting "FAILED:". Run from the repository's root. The
# numbers quoted in docs/results.md and the charts are not checked here.
set -uo pipefail
r=bench/results/phase1-failover
python3 bench/summarize_failover.py "$r" > /dev/null ||
  { echo "FAILED: the committed failover runs do not all count, or the target is not judged"; exit 1; }
git diff --exit-code -- "$r" ||
  { echo "FAILED: the committed failover summary is not what its run files give"; exit 1; }
grep -qF "These are the attempts recorded in the default evidence folder" "$r/attempts.md" ||
  { echo "FAILED: the failover attempts list does not cover the default evidence folder"; exit 1; }
commit="$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["commit"][:12])' "$r/summary.json")"
row="$(grep -E "^\| $commit \(reported here\) \|" "$r/attempts.md")" ||
  { echo "FAILED: the failover attempts list does not mark the summary's commit as the one reported"; exit 1; }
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
echo "the committed failover results check out"
