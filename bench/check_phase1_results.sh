#!/usr/bin/env bash
# The committed Phase 1 results (bench/results/phase1) checked as CI checks them:
#   - the committed summary is what the committed run files give: summarize writes it again,
#     from nothing (both summary files are removed first, so a summarize that fails before
#     writing leaves them missing, not unchanged), and git must see no change in the folder,
#     an untracked or deleted file included;
#   - the list of attempts covers the default evidence folder, not one set for the script's
#     tests (PHASE1_EVIDENCE), and its reported row is the summary's commit, marked.
# bench/summarize_phase1.py exits 1 when a run did not count, as some of these did, so
# only 0 and 1 are accepted from it. Each failure prints a line starting "FAILED:". Run from
# the repository's root. The numbers quoted in docs/results.md and the charts are not
# checked here.
set -uo pipefail
r=bench/results/phase1
if [ ! -f "$r/summary.json" ] || [ ! -f "$r/summary.md" ]; then
  echo "FAILED: the committed Phase 1 results have no summary"; exit 1
fi
rm -f "$r/summary.json" "$r/summary.md"
python3 bench/summarize_phase1.py "$r" > /dev/null; rc=$?
[ "$rc" -le 1 ] || { echo "FAILED: bench/summarize_phase1.py failed (exit $rc)"; exit 1; }
changed="$(git status --porcelain --untracked-files=all -- "$r")" ||
  { echo "FAILED: git status failed"; exit 1; }
[ -z "$changed" ] ||
  { echo "FAILED: the committed Phase 1 summary is not what its run files give:"; echo "$changed"; exit 1; }
grep -qF "These are the attempts recorded in the default evidence folder" "$r/attempts.md" ||
  { echo "FAILED: the Phase 1 attempts list does not cover the default evidence folder"; exit 1; }
commit="$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["commits"][0][:12])' "$r/summary.json")" ||
  { echo "FAILED: the summary names no commit"; exit 1; }
grep -qE "^\| $commit \(reported here\) \|" "$r/attempts.md" ||
  { echo "FAILED: the Phase 1 attempts list does not mark the summary's commit as the one reported"; exit 1; }
echo "the committed Phase 1 results check out (summarize exit $rc: 1 means some runs did not count)"
