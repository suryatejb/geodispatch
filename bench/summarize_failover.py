"""The failover measurement at production's timing (#66): the rules, and the summary.

    python3 bench/summarize_failover.py bench/results/phase1-failover   # the summary
    python3 bench/summarize_failover.py --check <run folder>              # does one run count?
    python3 bench/summarize_failover.py --runs                            # how many runs

bench/failover.sh makes RUNS runs of the failure test's good case ("leader killed") with
GEODISPATCH_FAILURE_TICK=production, each in a folder of its own (run1, run2, ...) holding:
run.status (how the test ended), commit (the clean commit it was built from), machine
(where it ran), and the test's leader-killed.json and leader-killed.csv. The rules were written before any run
(docs/notes/2027-01-01-the-failover-measured-at-productions-timing.md).

A run counts only if the test ended with exit 0, its report lists no problem, and it names
production's timing (TICK, ELECTION_TICKS). Nothing is reported unless every run names
the same commit and the same machine. "Writable again" is the time from the kill to the end of the first write
started after the kill that the shard answered with a result (FirstAnsweredMs). The
outline's target (the shard writable again within 2 s) is met only if all RUNS runs count
and each one's FirstAnsweredMs is under TARGET_MS. The summary also says whether every
client could write again within TARGET_MS (UnavailableMs), which is stricter.
"""

from __future__ import annotations

import json
import os
import statistics
import sys

RUNS = 10
TICK = "100ms"
ELECTION_TICKS = 10
TARGET_MS = 2000.0
REPORT = "leader-killed.json"
OPS = "leader-killed.csv"
FIGURES = ("ElectionMs", "FirstAnsweredMs", "UnavailableMs", "LongestGapMs")


def problems(run_dir: str) -> list[str]:
    """Why the run in run_dir does not count; empty if it counts."""
    found = []
    try:
        with open(os.path.join(run_dir, "run.status"), encoding="utf-8") as f:
            status = f.read().strip()
    except OSError:
        return ["no run.status"]
    if status != "exit 0":
        found.append(f"the test ended with {status!r}, not 'exit 0'")
    try:
        with open(os.path.join(run_dir, REPORT), encoding="utf-8") as f:
            rep = json.load(f)
    except (OSError, ValueError) as e:
        return found + [f"no readable {REPORT}: {e.__class__.__name__}"]
    if not isinstance(rep, dict):
        return found + [f"{REPORT} is not an object"]
    if rep.get("Tick") != TICK or rep.get("ElectionTicks") != ELECTION_TICKS:
        found.append(f"not at production's timing: tick {rep.get('Tick')!r}, election ticks {rep.get('ElectionTicks')!r}"
                     f" (want {TICK!r}, {ELECTION_TICKS})")
    report = rep.get("Report")
    if not isinstance(report, dict):
        found.append("no Report")
    elif report.get("Problems"):
        found.append(f"the failure test's checks found problems: {report.get('Problems')}")
    for k in FIGURES:
        v = rep.get(k)
        if not isinstance(v, (int, float)) or isinstance(v, bool) or v < 0:
            found.append(f"{k} is not a time: {v!r}")
    if not os.path.isfile(os.path.join(run_dir, OPS)):
        found.append(f"no {OPS}")
    if not commit_of(run_dir):
        found.append("no commit")
    if not machine_of(run_dir):
        found.append("no machine")
    return found


def machine_of(run_dir: str) -> str:
    try:
        with open(os.path.join(run_dir, "machine"), encoding="utf-8") as f:
            return f.read().strip()
    except OSError:
        return ""


def commit_of(run_dir: str) -> str:
    try:
        with open(os.path.join(run_dir, "commit"), encoding="utf-8") as f:
            c = f.read().strip()
    except OSError:
        return ""
    return c if len(c) == 40 and all(ch in "0123456789abcdef" for ch in c) else ""


def summarize(results: str) -> dict:
    """The summary of results/run1 .. runRUNS. A run folder that is missing does not count."""
    runs, commits, machines = [], set(), set()
    for n in range(1, RUNS + 1):
        d = os.path.join(results, f"run{n}")
        if not os.path.isdir(d):
            runs.append({"run": n, "counts": False, "problems": ["not run"]})
            continue
        p = problems(d)
        entry = {"run": n, "counts": not p, "problems": p}
        c = commit_of(d)
        if c:
            commits.add(c)
        m = machine_of(d)
        if m:
            machines.add(m)
        if not p:
            with open(os.path.join(d, REPORT), encoding="utf-8") as f:
                rep = json.load(f)
            entry.update({k: float(rep[k]) for k in FIGURES})
        runs.append(entry)
    out = {"runs": runs, "target_ms": TARGET_MS, "tick": TICK, "election_ticks": ELECTION_TICKS}
    if len(commits) > 1:
        out["problems"] = [f"the runs come from {len(commits)} commits: {sorted(commits)}; nothing is reported"]
        return out
    if len(machines) > 1:
        out["problems"] = [f"the runs come from {len(machines)} machine set-ups: {sorted(machines)}; nothing is reported"]
        return out
    out["commit"] = next(iter(commits), "")
    out["machine"] = next(iter(machines), "")
    counted = [r for r in runs if r["counts"]]
    out["counted"] = len(counted)
    if counted:
        out["median"] = {k: statistics.median(r[k] for r in counted) for k in FIGURES}
        out["max"] = {k: max(r[k] for r in counted) for k in FIGURES}
        # The run drawn as the timeline: the one with the median FirstAnsweredMs (the lower
        # of the two middle ones when the count is even), the earlier run on a tie.
        order = sorted(counted, key=lambda r: (r["FirstAnsweredMs"], r["run"]))
        out["drawn"] = order[(len(order) - 1) // 2]["run"]
    if len(counted) == RUNS:
        out["target_met"] = all(r["FirstAnsweredMs"] < TARGET_MS for r in counted)
        out["every_client_within_target"] = all(r["UnavailableMs"] < TARGET_MS for r in counted)
    else:
        out["target_met"] = None  # not judged: not every run counts
        out["problems"] = [f"only {len(counted)} of {RUNS} runs count; the target is not judged"]
    return out


def markdown(s: dict) -> str:
    lines = [f"# The failover at production's timing (tick {s['tick']}, {s['election_ticks']} ticks)", ""]
    for p in s.get("problems", []):
        lines.append(f"**Not reported in full:** {p}")
        lines.append("")
    lines += ["| Run | Counts | New leader's line (ms) | Writable again (ms) | Every client (ms) | Longest gap (ms) |",
              "|---|---|---|---|---|---|"]
    for r in s["runs"]:
        if r["counts"]:
            lines.append(f"| {r['run']} | yes | {r['ElectionMs']:.0f} | {r['FirstAnsweredMs']:.0f} | "
                         f"{r['UnavailableMs']:.0f} | {r['LongestGapMs']:.0f} |")
        else:
            lines.append(f"| {r['run']} | no: {'; '.join(r['problems'])} | | | | |")
    if "median" in s:
        m, x = s["median"], s["max"]
        lines.append(f"| median | | {m['ElectionMs']:.0f} | {m['FirstAnsweredMs']:.0f} | {m['UnavailableMs']:.0f} | {m['LongestGapMs']:.0f} |")
        lines.append(f"| max | | {x['ElectionMs']:.0f} | {x['FirstAnsweredMs']:.0f} | {x['UnavailableMs']:.0f} | {x['LongestGapMs']:.0f} |")
    lines.append("")
    if s.get("target_met") is None:
        lines.append(f"Target (writable again within {s['target_ms'] / 1000:g} s in every run): not judged.")
    else:
        lines.append(f"Target (writable again within {s['target_ms'] / 1000:g} s in every run): "
                     f"{'met' if s['target_met'] else 'not met'}. Every client within it in every run: "
                     f"{'yes' if s['every_client_within_target'] else 'no'}.")
    if "drawn" in s:
        lines.append(f"Timeline drawn: run {s['drawn']} (the median time to writable again).")
    if s.get("commit"):
        lines.append(f"Commit: {s['commit']}.")
    if s.get("machine"):
        lines.append(f"Where it ran: {s['machine']}.")
    return "\n".join(lines) + "\n"


def main(argv: list[str]) -> int:
    if argv[1:] == ["--runs"]:
        print(RUNS)
        return 0
    if len(argv) == 3 and argv[1] == "--check":
        p = problems(argv[2])
        for x in p:
            print(f"does not count: {x}")
        return 1 if p else 0
    if len(argv) != 2 or argv[1].startswith("-"):
        print(__doc__.strip().splitlines()[0], file=sys.stderr)
        return 2
    s = summarize(argv[1])
    with open(os.path.join(argv[1], "summary.json"), "w", encoding="utf-8") as f:
        json.dump(s, f, indent=2)
        f.write("\n")
    with open(os.path.join(argv[1], "summary.md"), "w", encoding="utf-8") as f:
        f.write(markdown(s))
    sys.stdout.write(markdown(s))
    return 0 if s.get("target_met") is not None and not s.get("problems") else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv))
