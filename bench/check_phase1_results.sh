#!/usr/bin/env bash
# The committed Phase 1 results (bench/results/phase1) checked as CI checks them:
#   - the committed summary is what the committed run files give: summarize writes it again,
#     from nothing (both summary files are removed first, so a summarize that fails before
#     writing leaves them missing, not unchanged), and git must see no change in the folder,
#     an untracked or deleted file included; a summarize that crashes (a Python traceback)
#     fails the check, whatever its exit status;
#   - the summary comes from the default evidence folder, with no runs mixed from more than
#     one commit or machine set-up; every run file that can be read (summarize lists the
#     others as unreadable) names one commit, counted or not, except a run whose status
#     says the runner found it built from another commit (the runner stops there, but the
#     run file stays, and a later call at the same commit goes on): that status must name
#     the commit its file names and the attempt's commit, which must differ. The summary
#     names that commit, or none when no run counted. The committed Go set-up (go-setup)
#     names the Go version every run file was built with, except a run whose status says
#     the Go set-up changed or was refused around it (the runner stops there too), or one
#     built from another commit (stopped before its Go set-up was checked); with no other
#     run file, there is no Go version to compare. summarize labels such a run's figures
#     with the commit it was built from, its Go version when that is not the set-up's, and
#     a Go stop's status (the set-up covers more than the version). The statuses are
#     matched as bench/phase1.sh writes them (a file's commit whose printed form has
#     whitespace in it is not matched, and the check fails safe on it). A run cut off
#     after its result was copied and before its status was written keeps "started; did
#     not finish" beside its file, and if that file names another commit or Go, the check
#     fails although the attempt is right: it fails safe there;
#   - the committed start time (attempt-started) is a UTC time as the runner writes it,
#     no later than the earliest run's start in the run files, and at most 10 minutes
#     before it (the runner writes it just before the first run, whose build, group start
#     and vehicle set-up come before the run's own start: 7 s in the committed attempt), so
#     it can't be edited with the list's row alone. An attempt with no run file from its
#     first 10 minutes (runs that did not finish, or left no result) would fail this
#     although it is right: the check fails safe there, and would have to be changed for
#     such an attempt;
#   - the list of attempts covers the default evidence folder, not one set for the script's
#     tests (PHASE1_EVIDENCE), marks exactly one row "(reported here)", and has exactly one
#     row for the attempt's commit: that one, with the committed start time, and the runs
#     that count and the target's verdict that the summary gives.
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
import datetime, glob, json, os, re, sys
sys.path.insert(0, "bench")
import summarize_phase1 as p1
r = sys.argv[1]
s = json.load(open(os.path.join(r, "summary.json"), encoding="utf-8"))
if s["evidence_folder"] != "default":
    sys.exit(f"the summary's runs come from the {s['evidence_folder']!r} evidence folder, not the default one")
if s["mixed"] or len(s["commits"]) > 1:
    sys.exit(f"the summary's runs come from more than one commit or machine set-up: {s['commits']}")
# The run files that can be read (summarize lists the others as unreadable), each with its
# status. Every one is from one commit, whether it counted or not, except a run the runner
# found built from another commit: it stops there and says so in the run's status, but the
# run file stays in the attempt, which a later call at the same commit goes on with. Such
# a status must be true to its file, and name the attempt's commit. The summary names only
# the commits of runs that count, none if none did. A value that is not a string (or none)
# goes into the sets as its repr, and the sets are sorted by repr, so that a run file
# with no commit, or one of another type, is reported, not a crash.
runs = []
for f in sorted(glob.glob(os.path.join(r, "*", "run*.json"))):
    try:
        with open(f, encoding="utf-8") as fh:
            d = json.load(fh)
    except (OSError, ValueError):
        continue
    if isinstance(d, dict):
        runs.append((f, d, p1.read_status(f) or ""))
def key(v):
    return v if v is None or isinstance(v, str) else repr(v)
# As bench/phase1.sh writes them (its "built from" line prints the file's commit as Python
# prints it: None when there is none, nothing when it is empty).
BUILT = re.compile(r"exit -?\d+; built from (\S*), not ([0-9a-f]{40})")
GOSTOP = re.compile(r"exit -?\d+; the Go set-up (changed during the run|after the run was refused or could not be read; see \S+ in the evidence folder)")
built = [(f, d, m) for f, d, st in runs if (m := BUILT.fullmatch(st))]
others = [(f, d, st) for f, d, st in runs if not BUILT.fullmatch(st)]
commits = sorted({key(d.get("git_commit")) for _, d, _ in others} | {m.group(2) for *_, m in built}, key=repr)
if len(commits) != 1 or not isinstance(commits[0], str) or not re.fullmatch(r"[0-9a-f]{40}", commits[0]):
    sys.exit(f"the run files do not all name one commit: {commits}")
commit = commits[0]
for f, d, m in built:
    if m.group(1) != str(d.get("git_commit")):
        sys.exit(f"{os.path.relpath(f, r)}'s status says it was built from {m.group(1)!r}, but its file names {d.get('git_commit')!r}")
    if m.group(1) == commit:
        sys.exit(f"{os.path.relpath(f, r)}'s status says it was built from another commit than the attempt's, but names the attempt's, {commit}")
if s["commits"] not in ([], commits):
    sys.exit(f"the summary names the commits {s['commits']}, but the run files {commits}")
# The Go set-up recorded for the attempt names the Go every run was built with, except the
# runs stopped for their Go set-up, or built from another commit (stopped before it).
if not os.path.isfile(os.path.join(r, "go-setup")):
    sys.exit("the committed results have no go-setup, so the runs' Go can't be compared")
setup = open(os.path.join(r, "go-setup"), encoding="utf-8").read().split()
gos = sorted({key(d.get("go_version")) for _, d, st in others if not GOSTOP.fullmatch(st)}, key=repr)
if len(setup) < 3 or setup[:2] != ["go", "version"] or gos not in ([], [setup[2]]):
    sys.exit(f"the committed Go set-up names {' '.join(setup[:3])!r}, but the run files {gos}")
n = sum(len(v["runs"]) if v["reported"] else len(v.get("counted_runs", [])) for v in s["settings"].values())
verdict = {True: "met", False: "not met", None: "not reported"}[s["target"]]
if not os.path.isfile(os.path.join(r, "attempt-started")):
    sys.exit("the committed results have no attempt-started")
started = open(os.path.join(r, "attempt-started"), encoding="utf-8").read().strip()
if not re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ", started):
    sys.exit(f"the committed start time {started!r} is not a UTC time as the runner writes it (YYYY-MM-DDTHH:MM:SSZ)")
begun = [d["started"] for _, d, _ in runs if isinstance(d.get("started"), str)]
bad = [t for t in begun if not re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z", t)]
if not begun or bad:
    sys.exit(f"the run files' start times are missing or not UTC times: {bad or 'none'}")
def when(t):  # "2027-01-01T23:58:03.435762325Z" or "...:56Z", to the second, as UTC
    return datetime.datetime.strptime(t[:19], "%Y-%m-%dT%H:%M:%S")
try:
    first = min(begun, key=when)
    gap = (when(first) - when(started)).total_seconds()
except ValueError as e:  # in the format, but not a real time (a 30 February, a 25th hour)
    sys.exit(f"a start time is not a real time: {e}")
if not 0 <= gap <= 600:
    sys.exit(f"the committed start time {started} is not within 10 minutes before the first run's start, {first}")
print(f"| {commit[:12]} (reported here) | {started} | {n} of {p1.RUNS * len(p1.settings())} | {verdict} |")
EOF
)"; rc2=$?
if grep -q "^Traceback (most recent call last):" "$err"; then
  fail "the Phase 1 summary's own checks crashed (exit $rc2):" "$(tail -n 3 "$err")"
fi
[ "$rc2" = 0 ] ||
  fail "the Phase 1 summary, run files, Go set-up or start times do not name one attempt from the default evidence folder:" "$(cat "$err")"
commit="${want:2:12}"
rows="$(grep -cE "^\| $commit( |\|)" "$r/attempts.md")"
[ "$rows" = 1 ] || fail "the Phase 1 attempts list has $rows rows for the attempt's commit $commit, not one"
grep -qxF "$want" "$r/attempts.md" ||
  fail "the Phase 1 attempts list's row for the attempt's commit is not the one the summary gives:" "want: $want"
marks="$(grep -cF "(reported here)" "$r/attempts.md")"
[ "$marks" = 1 ] || fail "the Phase 1 attempts list marks $marks rows as reported here, not one"
echo "the committed Phase 1 results check out (summarize exit $rc: 1 means some runs did not count)"
