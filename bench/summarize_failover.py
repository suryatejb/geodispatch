"""The failover measurement at production's timing (#66): the rules, and the summary.

    python3 bench/summarize_failover.py bench/results/phase1-failover   # the summary
    python3 bench/summarize_failover.py --check <run folder>              # does one run count?
    python3 bench/summarize_failover.py --runs                            # how many runs
    python3 bench/summarize_failover.py --attempts <results root> [<reported> [<folder>]]  # every attempt

bench/failover.sh makes RUNS runs of the failure test's good case ("leader killed") with
GEODISPATCH_FAILURE_TICK=production, each in a folder of its own (run1, run2, ...) holding:
run.status (how the test ended), commit (the clean commit it was built from), machine
(where it ran), clocks (the run's elapsed time by the wall clock and by the monotonic
clock), binary (who built the test binary), memory (the memory available before it, and
where that figure came from), load (the load average before it), and the test's
leader-killed.json and leader-killed.csv. The rules were first written before any run at
production's tick, and revised during the reviews of this change, before the measurement
(docs/notes/2027-01-01-the-failover-measured-at-productions-timing.md).

A run counts only if the test ended with exit 0, its report lists no problem, it names
production's timing (TICK, ELECTION_TICKS) and the run's settings, its wall-clock and
monotonic times agree within CLOCKS_AGREE_S (no sign that the machine slept during it),
failover.sh built its binary from the run's commit, its memory figure came from
/proc/meminfo, and its folder holds the calls, the commit and the machine. Nothing is
reported unless every run names the same commit, the same machine and the same settings. "Writable again" is the time from
the kill to the end of the first write started after the kill that the shard answered
with a result (FirstAnsweredMs). The outline's target (the shard writable again within
2 s) is met only if all RUNS runs count and each one's FirstAnsweredMs is under TARGET_MS.
The summary also says whether every client could write again within TARGET_MS
(UnavailableMs), which is stricter.

drawable() is what the charts (bench/plot_failover.py) may be drawn from; it needs no
matplotlib, so that its refusals are tested in CI.
"""

from __future__ import annotations

import csv
import json
import os
import statistics
import sys

RUNS = 10
TICK = "100ms"
ELECTION_TICKS = 10
TARGET_MS = 2000.0
CLOCKS_AGREE_S = 2.0
SEND_WAIT_MS = 500.0  # the failure test sends the catch-up's first write this long after it sees an install
REPORT = "leader-killed.json"
OPS = "leader-killed.csv"
FIGURES = ("ElectionMs", "FirstAnsweredMs", "UnavailableMs", "LongestGapMs")
SETTINGS = ("SnapshotEvery", "KeepEntries", "TryTimeoutMs")


def is_time(v) -> bool:
    return isinstance(v, (int, float)) and not isinstance(v, bool) and v >= 0


def read(run_dir: str, name: str) -> str:
    try:
        with open(os.path.join(run_dir, name), encoding="utf-8") as f:
            return f.read().strip()
    except OSError:
        return ""


def setup_of(rep: dict) -> tuple:
    """The run's settings, which every run must share: the captions take them from one."""
    return tuple(rep.get(k) for k in SETTINGS + ("DataFS",))


def clocks_of(run_dir: str):
    """The run's (wall, monotonic) elapsed seconds from its clocks file, or None."""
    try:
        with open(os.path.join(run_dir, "clocks"), encoding="utf-8") as f:
            words = f.read().split()
        wall, mono = float(words[words.index("wall") + 1]), float(words[words.index("monotonic") + 1])
    except (OSError, ValueError, IndexError):
        return None
    return wall, mono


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
        if not is_time(rep.get(k)):
            found.append(f"{k} is not a time: {rep.get(k)!r}")
    for k in SETTINGS:
        if not is_time(rep.get(k)):
            found.append(f"the setting {k} is not recorded: {rep.get(k)!r}")
    if not isinstance(rep.get("DataFS"), str) or not rep.get("DataFS"):
        found.append("the data's file system is not recorded")
    c = clocks_of(run_dir)
    if c is None:
        found.append("no clocks")
    elif abs(c[0] - c[1]) > CLOCKS_AGREE_S:
        found.append(f"the clocks disagree: {c[0]:.1f} s by the wall clock, {c[1]:.1f} s monotonic (the machine may have slept)")
    if not os.path.isfile(os.path.join(run_dir, OPS)):
        found.append(f"no {OPS}")
    if not commit_of(run_dir):
        found.append("no commit")
    elif read(run_dir, "binary") != f"built by failover.sh from {commit_of(run_dir)}":
        found.append(f"the binary was not built by failover.sh from the run's commit: {read(run_dir, 'binary')!r}")
    if not read(run_dir, "memory").endswith(", from /proc/meminfo"):
        found.append(f"the memory figure is not from /proc/meminfo: {read(run_dir, 'memory')!r}")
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
    runs, commits, machines, setups = [], set(), set(), set()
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
            setups.add(setup_of(rep))
        runs.append(entry)
    out = {"runs": runs, "target_ms": TARGET_MS, "tick": TICK, "election_ticks": ELECTION_TICKS}
    if len(commits) > 1:
        out["problems"] = [f"the runs come from {len(commits)} commits: {sorted(commits)}; nothing is reported"]
        return out
    if len(machines) > 1:
        out["problems"] = [f"the runs come from {len(machines)} machine set-ups: {sorted(machines)}; nothing is reported"]
        return out
    if len(setups) > 1:
        out["problems"] = [f"the runs have {len(setups)} sets of settings {SETTINGS + ('DataFS',)}: {sorted(map(str, setups))}; nothing is reported"]
        return out
    out["commit"] = next(iter(commits), "")
    out["machine"] = next(iter(machines), "")
    counted = [r for r in runs if r["counts"]]
    out["counted"] = len(counted)
    if counted:
        out["median"] = {k: statistics.median(r[k] for r in counted) for k in FIGURES}
        out["max"] = {k: max(r[k] for r in counted) for k in FIGURES}
        # The run drawn as the timeline: the lower of the two middle runs by FirstAnsweredMs
        # (with an odd count, the middle one), the earlier run on a tie.
        order = sorted(counted, key=lambda r: (r["FirstAnsweredMs"], r["run"]))
        out["drawn"] = order[(len(order) - 1) // 2]["run"]
    if len(counted) == RUNS:
        out["target_met"] = all(r["FirstAnsweredMs"] < TARGET_MS for r in counted)
        out["every_client_within_target"] = all(r["UnavailableMs"] < TARGET_MS for r in counted)
    else:
        out["target_met"] = None  # not judged: not every run counts
        out["problems"] = [f"only {len(counted)} of {RUNS} runs count; the target is not judged"]
    return out


def drawable(results: str):
    """The summary, and the drawn run's report and calls, for the charts; raises ValueError
    if they must not be drawn: a summary that does not report in full or no longer matches
    the runs (so the drawn run counts), no calls, or no catch-up by snapshot: an install
    between the restart and the first write's sending, and an answer no earlier than that."""
    with open(os.path.join(results, "summary.json"), encoding="utf-8") as f:
        s = json.load(f)
    if s.get("problems") or s.get("target_met") is None or "drawn" not in s:
        raise ValueError(f"the summary does not report in full: {s.get('problems')}")
    # A summary that still matches the runs names a drawn run that counts.
    if json.loads(json.dumps(summarize(results))) != s:
        raise ValueError("summary.json does not match the runs: summarize them again")
    run_dir = os.path.join(results, f"run{s['drawn']}")
    with open(os.path.join(run_dir, REPORT), encoding="utf-8") as f:
        rep = json.load(f)
    with open(os.path.join(run_dir, OPS), encoding="utf-8", newline="") as f:
        ops = list(csv.DictReader(f))
    if not ops:
        raise ValueError("the drawn run has no calls")
    if not catch_up_drawable(rep.get("CatchUp")):
        raise ValueError(f"the drawn run has no snapshot catch-up to draw: {rep.get('CatchUp')!r}")
    return s, rep, ops


def catch_up_drawable(cu) -> bool:
    """Whether the catch-up can be drawn: an install after the restart, and the first write
    sent at least SEND_WAIT_MS after the first install (the test sends it only once it has
    seen one, and waits that long) and answered no earlier than it was sent."""
    number = lambda v: isinstance(v, (int, float)) and not isinstance(v, bool)  # noqa: E731
    try:
        first = min(i["AtMs"] for i in cu["Installs"])
        return all(number(i["AtMs"]) for i in cu["Installs"]) \
            and all(number(cu[k]) for k in ("RestartedMs", "SentMs", "AnsweredMs")) \
            and cu["RestartedMs"] < first and first + SEND_WAIT_MS <= cu["SentMs"] <= cu["AnsweredMs"]
    except (KeyError, TypeError, ValueError):  # not a dict, a missing time, no install
        return False


FOLDERS = {
    "default": "These are the attempts recorded in the default evidence folder (from WSL, the "
               "Windows user's local application data).",
    "FAILOVER_EVIDENCE": "These are the attempts recorded in a folder set by FAILOVER_EVIDENCE, for the "
                         "script's tests, whose runs are not a measurement: attempts recorded in the "
                         "default evidence folder, or anywhere else, are not listed.",
}


def attempts(root: str, reported: str = "", folder: str = "") -> str:
    """Every attempt under root (one folder per commit, as bench/failover.sh keeps them), in
    the order they started, with how many of its runs count and its verdict, as Markdown;
    the one named reported is marked, and folder (default or FAILOVER_EVIDENCE) says which
    evidence folder root is in: attempts recorded in another are not listed."""
    # A folder set for the script's tests holds no measurement, and its title says so.
    title = ("# Every attempt in a folder for the runner's tests (not a measurement)"
             if folder == "FAILOVER_EVIDENCE" else "# Every attempt at the failover measurement")
    lines = [title, "",
             "One line per commit the runs were made from, in the order the attempts started; "
             "the attempt reported is the one in this folder, marked. "
             + FOLDERS.get(folder, "Which evidence folder they were recorded in is not known: attempts "
                                   "recorded in any other are not listed."), "",
             "| Commit | Started (UTC) | Runs that count | Target (every run writable again within 2 s) |",
             "|---|---|---|---|"]
    rows = []
    for name in os.listdir(root):
        d = os.path.join(root, name)
        if not os.path.isdir(d):
            continue
        s = summarize(d)
        verdict = {True: "met", False: "not met", None: "not judged"}[s.get("target_met")] \
            if "target_met" in s else "not reported: " + "; ".join(s.get("problems", []))
        started = read(d, "attempt-started")  # none recorded: sorted first, as "unknown"
        mark = " (reported here)" if name == reported else ""
        rows.append((started, name, f"| {name}{mark} | {started or 'unknown'} | {s.get('counted', 0)} of {RUNS} | {verdict} |"))
    lines += [r for *_, r in sorted(rows)]
    return "\n".join(lines) + "\n"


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
        lines.append(f"Timeline drawn: run {s['drawn']} (the lower of the two middle runs by time to writable again).")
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
    if len(argv) in (3, 4, 5) and argv[1] == "--attempts":
        sys.stdout.write(attempts(*argv[2:]))
        return 0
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
