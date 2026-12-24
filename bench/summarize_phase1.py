"""The Phase 1 measurements: their settings, the checks a run must pass, and the summary.

    python3 bench/summarize_phase1.py --settings        # one line per setting: name, then assignd flags | assignload flags
    python3 bench/summarize_phase1.py --check <result.json> <setting>
    python3 bench/summarize_phase1.py [results dir]     # writes summary.md and summary.json there

The rules were written down before the runs, in
docs/notes/2026-12-24-phase-1-measurements-decided-before-the-runs.md. A run counts only
if every check below passes; a setting is reported only if all three of its runs count.
"""

import json
import os
import statistics
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from runcheck import provenance_problem, same  # noqa: E402

RATES = (250, 500, 1000, 2000)
RUNS = 3
DURATION, WARMUP = "70s", "10s"
COMMON = ["-duration", DURATION, "-warmup", WARMUP, "-vehicles", "2000", "-max-in-flight", "256", "-arrivals", "even"]
COMMIT = "geodispatch_commit_duration_seconds"
SNAPSHOT = "geodispatch_snapshot_duration_seconds"
TARGET_RATE, TARGET_SHARE = 500, 0.99


def settings():
    """Each setting's name, its assignd flags and its assignload flags (the seed is the run's number)."""
    out = {}
    for batch in ("on", "off"):
        for rate in RATES:
            out[f"batch-{batch}-{rate}"] = (["-batch=" + ("true" if batch == "on" else "false")], ["-rate", str(rate)] + COMMON)
    return out


# What the replica's server info must say, whatever the setting: the production defaults.
SERVER_DEFAULTS = {"tick": "100ms", "election_ticks": "10", "expire_every": "1s", "snapshot_every": "0", "keep_entries": "0"}
# assignload flag -> the field of the result's "config" that records it.
CONFIG_FIELDS = {"-rate": "assign_rate_per_sec", "-duration": "duration", "-warmup": "warmup", "-vehicles": "vehicles",
                 "-max-in-flight": "max_in_flight", "-arrivals": "arrivals", "-seed": "seed"}


def run_problem(d, setting, run):
    """Why a result can't count as run <run> of <setting>, or None."""
    server_flags, loadgen_flags = settings()[setting]
    problem = provenance_problem(d)
    if problem:
        return problem
    if d.get("valid") is not True:
        return f"the run is invalid: {d.get('invalid_because')}"
    info = d["server"]["info"]
    want = {**SERVER_DEFAULTS, "server": "assignd", "batch": server_flags[0].split("=")[1]}
    for k, v in want.items():
        if info.get(k) != v:
            return f"the server's {k} is {info.get(k)!r}, not {v!r}"
    flags = loadgen_flags + ["-seed", str(run)]
    for i in range(0, len(flags), 2):
        field = CONFIG_FIELDS[flags[i]]
        if not same(flags[i + 1], d["config"].get(field)):
            return f"{field} is {d['config'].get(field)!r}, not {flags[i + 1]!r}"
    if d["server"].get("histograms", {}).get(COMMIT, {}).get("count", 0) <= 0:
        return "the server reported no commit times"
    return None


def figures(d):
    """The numbers one run gives."""
    a, h = d["assign"], d["server"]["histograms"]
    warm, length = int(WARMUP[:-1]), int(DURATION[:-1]) - int(WARMUP[:-1])  # the measured window
    window = a["ok_replies_per_second"][warm:warm + length]
    snap = h.get(SNAPSHOT, {"count": 0})
    return {
        "ok_assigns_per_sec": sum(window) / length,
        "assign_p50_ms": a["latency_from_scheduled"]["p50_ms"],
        "assign_p99_ms": a["latency_from_scheduled"]["p99_ms"],
        "assign_p99_9_ms": a["latency_from_scheduled"]["p99_9_ms"],
        "commit_p50_ms": h[COMMIT]["p50"]["estimate_ms"],
        "commit_p99_ms": h[COMMIT]["p99"]["estimate_ms"],
        "commit_count": h[COMMIT]["count"],
        "snapshots": snap["count"],
        "snapshot_p50_ms": snap["p50"]["estimate_ms"] if snap["count"] else None,
        "snapshot_p99_ms": snap["p99"]["estimate_ms"] if snap["count"] else None,
    }


def summarize(results):
    """The summary of a results folder: results/<setting>/run<N>.json."""
    out = {"settings": {}, "problems": [], "machine": ""}
    notes = set()
    for setting in settings():
        runs, problems = [], []
        for run in range(1, RUNS + 1):
            path = os.path.join(results, setting, f"run{run}.json")
            try:
                with open(path, encoding="utf-8") as f:
                    d = json.load(f)
                problem = run_problem(d, setting, run)
            except FileNotFoundError:
                problem = "no result"
            except (OSError, ValueError, KeyError, TypeError) as e:
                problem = f"unreadable result: {e!r}"
            if problem:
                problems.append(f"{setting} run {run}: {problem}")
            else:
                runs.append(figures(d))
                notes.add(d["config"].get("note", ""))
        out["problems"] += problems
        if problems:
            out["settings"][setting] = {"reported": False}
            continue
        med = {k: statistics.median(r[k] for r in runs) for k in runs[0] if all(r[k] is not None for r in runs)}
        out["settings"][setting] = {"reported": True, "median": med, "runs": runs}
    # Where the runs ran, as each recorded it (the replicas' and the generator's CPUs).
    out["machine"] = "; ".join(sorted(n for n in notes if n))
    target = out["settings"].get(f"batch-on-{TARGET_RATE}", {})
    out["target"] = None if not target.get("reported") else all(
        r["ok_assigns_per_sec"] >= TARGET_SHARE * TARGET_RATE for r in target["runs"])
    return out


def markdown(s):
    lines = ["# Phase 1 measurements: summary", "",
             "Written by bench/summarize_phase1.py from the result files beside it. Medians of three runs.", "",
             f"Where they ran: {s['machine'] or 'not recorded'}", "",
             "| Setting | OK assigns/s | assign p50 / p99 / p99.9 (ms) | commit p50 / p99 (ms) | snapshots, p50 / p99 (ms) |",
             "|---|---|---|---|---|"]
    for name, v in s["settings"].items():
        if not v["reported"]:
            lines.append(f"| {name} | not reported: a run did not count | | | |")
            continue
        m = v["median"]
        snap = f"{m['snapshots']:.0f}, {m['snapshot_p50_ms']:.1f} / {m['snapshot_p99_ms']:.1f}" if "snapshot_p50_ms" in m else f"{m['snapshots']:.0f}"
        lines.append(f"| {name} | {m['ok_assigns_per_sec']:.1f} | {m['assign_p50_ms']:.2f} / {m['assign_p99_ms']:.2f} / {m['assign_p99_9_ms']:.2f}"
                     f" | {m['commit_p50_ms']:.2f} / {m['commit_p99_ms']:.2f} | {snap} |")
    lines += ["", f"Target ({TARGET_RATE} assigns/s, batching on, every run at least {TARGET_SHARE:.0%} of it answered OK): "
              + {True: "met", False: "not met", None: "not reported"}[s["target"]], ""]
    if s["problems"]:
        lines += ["Runs that did not count:", ""] + [f"- {p}" for p in s["problems"]] + [""]
    return "\n".join(lines)


def main(argv):
    if argv[1:2] == ["--settings"]:
        for name, (server, loadgen) in settings().items():
            print(name, " ".join(server), "|", " ".join(loadgen))
        return 0
    if argv[1:2] == ["--check"]:
        path, setting = argv[2], argv[3]
        run = int(os.path.basename(path).removeprefix("run").removesuffix(".json"))
        try:
            with open(path, encoding="utf-8") as f:
                problem = run_problem(json.load(f), setting, run)
        except (OSError, ValueError, KeyError, TypeError) as e:
            problem = f"unreadable result: {e!r}"
        if problem:
            print(f"{path}: {problem}", file=sys.stderr)
            return 1
        return 0
    results = argv[1] if len(argv) > 1 else os.path.join(os.path.dirname(os.path.abspath(__file__)), "results", "phase1")
    s = summarize(results)
    with open(os.path.join(results, "summary.json"), "w", encoding="utf-8", newline="\n") as f:
        json.dump(s, f, indent=1)
        f.write("\n")
    with open(os.path.join(results, "summary.md"), "w", encoding="utf-8", newline="\n") as f:
        f.write(markdown(s))
    print(markdown(s))
    return 0 if not s["problems"] else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv))
