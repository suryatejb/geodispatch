#!/usr/bin/env bash
# The committed Phase 1 results (bench/results/phase1) checked as CI checks them:
#   - the committed summary is what the committed run files give: summarize writes it again,
#     from nothing (both summary files are removed first, so a summarize that fails before
#     writing leaves them missing, not unchanged), and git must see no change in the folder,
#     an untracked or deleted file included; a summarize that crashes (a Python traceback)
#     fails the check, whatever its exit status;
#   - the summary covers one commit, from the default evidence folder, with no runs mixed
#     from more than one commit or machine set-up;
#   - the committed start time (attempt-started) is no later than the first run's start in
#     the run files, and at most 10 minutes before it (the runner writes it just before the
#     first run, whose build, group start and vehicle set-up come before the run's own
#     start: 7 s in the committed attempt), so it can't be edited with the list's row alone.
#     An attempt whose first run did not finish (it leaves no run file) and that went on
#     more than 10 minutes later would fail this although it is right: the check fails
#     safe there, and would have to be changed for such an attempt;
#   - the list of attempts covers the default evidence folder, not one set for the script's
#     tests (PHASE1_EVIDENCE), and has exactly one row for the summary's commit: marked
#     "(reported here)", with the committed start time, and the runs that count and the
#     target's verdict that the summary gives.
# A crash (a Python traceback) of summarize or of the summary's own checks below fails the
# check as a crash, not as one of the failures it looks for.
# Not checked: the other attempts' rows. Their run files are not committed, so nothing here
# can show that the list names every attempt, or that their rows are right.
# bench/summarize_phase1.py exits 1 when a run did not count, as some of these did, so
# only 0 and 1 are accepted from it. Each failure prints a line starting "FAILED:" and puts
# the committed summaries back. Run from the repository's root. The numbers quoted in
# docs/results.md and the charts are not checked here.
set -uo pipefail
r=bench/results/phase1
fail() { # fail <message> [detail]: report, put the committed summaries back, and stop
  echo "FAILED: $1"
  if [ -n "${2:-}" ]; then echo "$2"; fi
  git checkout -q -- "$r/summary.json" "$r/summary.md" 2> /dev/null
  exit 1
}
if [ ! -f "$r/summary.json" ] || [ ! -f "$r/summary.md" ]; then
  fail "the committed Phase 1 results have no summary"
fi
err="$(mktemp)" || fail "mktemp failed"
trap 'rm -f "$err"' EXIT
rm -f "$r/summary.json" "$r/summary.md"
python3 bench/summarize_phase1.py "$r" > /dev/null 2> "$err"; rc=$?
if grep -q "^Traceback (most recent call last):" "$err"; then
  fail "bench/summarize_phase1.py crashed (exit $rc):" "$(tail -n 3 "$err")"
fi
[ "$rc" -le 1 ] || fail "bench/summarize_phase1.py failed (exit $rc)"
changed="$(git status --porcelain --untracked-files=all -- "$r")" || fail "git status failed"
[ -z "$changed" ] ||
  fail "the Phase 1 results folder is not what is committed, or its summary not what its run files give:" "$changed"
grep -qF "These are the attempts recorded in the default evidence folder" "$r/attempts.md" ||
  fail "the Phase 1 attempts list does not cover the default evidence folder"
# The summary's own checks, then the row the list must have for its commit, made from it.
want="$(python3 - "$r" 2> "$err" <<'EOF'
import datetime, glob, json, os, sys
sys.path.insert(0, "bench")
import summarize_phase1 as p1
r = sys.argv[1]
s = json.load(open(os.path.join(r, "summary.json"), encoding="utf-8"))
if s["evidence_folder"] != "default":
    sys.exit(f"the summary's runs come from the {s['evidence_folder']!r} evidence folder, not the default one")
if s["mixed"] or len(s["commits"]) != 1:
    sys.exit(f"the summary's runs come from more than one commit or machine set-up: {s['commits']}")
n = sum(len(v["runs"]) if v["reported"] else len(v.get("counted_runs", [])) for v in s["settings"].values())
verdict = {True: "met", False: "not met", None: "not reported"}[s["target"]]
started = open(os.path.join(r, "attempt-started"), encoding="utf-8").read().strip() or "unknown"
def when(t):  # "2027-01-01T23:58:03.435762325Z" or "...:56Z", to the second, as UTC
    return datetime.datetime.strptime(t[:19], "%Y-%m-%dT%H:%M:%S")
first = min(json.load(open(f, encoding="utf-8"))["started"] for f in glob.glob(os.path.join(r, "*", "run*.json")))
gap = (when(first) - when(started)).total_seconds()
if not 0 <= gap <= 600:
    sys.exit(f"the committed start time {started} is not within 10 minutes before the first run's start, {first}")
print(f"| {s['commits'][0][:12]} (reported here) | {started} | {n} of {p1.RUNS * len(p1.settings())} | {verdict} |")
EOF
)"; rc2=$?
if grep -q "^Traceback (most recent call last):" "$err"; then
  fail "the Phase 1 summary's own checks crashed (exit $rc2):" "$(tail -n 3 "$err")"
fi
[ "$rc2" = 0 ] ||
  fail "the Phase 1 summary does not name one attempt from the default evidence folder, or its start time is wrong:" "$(cat "$err")"
commit="${want:2:12}"
rows="$(grep -cE "^\| $commit( |\|)" "$r/attempts.md")"
[ "$rows" = 1 ] || fail "the Phase 1 attempts list has $rows rows for the summary's commit $commit, not one"
grep -qxF "$want" "$r/attempts.md" ||
  fail "the Phase 1 attempts list's row for the summary's commit is not the one the summary gives:" "want: $want"
echo "the committed Phase 1 results check out (summarize exit $rc: 1 means some runs did not count)"
