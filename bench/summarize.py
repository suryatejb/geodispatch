"""Summarise the Phase 0 baseline from its result files.

    python bench/summarize.py

Reads bench/results/phase0/<setting>/run*.json and writes bench/results/phase0/summary.md
(the tables) and summary.json (the same numbers, for the charts). Only valid runs count
towards a median; every table says how many there were. Nothing here is measured: it only
reads what the runs saved.
"""

import glob
import json
import math
import os
import statistics
import sys

import runcheck

HERE = os.path.dirname(os.path.abspath(__file__))
RESULTS = os.path.join(HERE, "results", "phase0")

# The rules written down before the runs (docs/engineering-notes.md, 2026-12-21 and 22).
LOCK_RATIO = 3.0  # update p99 with queries over this many times the p99 without them
LOCK_FLOOR_MS = 5.0  # ... and above this
OVERHEAD_SHARE = 0.10  # profiling is "small" if it changes a p99 by less than 10%
OVERHEAD_FLOOR_MS = 0.1  # ... or 0.1 ms, whichever is larger
MIN_UPDATE_CALLS = 5000  # per run of the lock rule

UPD, QRY = "UpdateLocations", "FindNearest"
NO_FAULTS = runcheck.NO_FAULTS
seconds = runcheck.seconds
# What the runs of one setting must share: everything but the seed, which differs between
# the runs of poisson-k10.
SHARED = ("update_rate_per_sec", "query_rate_per_sec", "k", "duration", "warmup", "vehicles",
          "batch_size", "max_in_flight_per_stream", "arrivals")
SHARED_SERVER = ("cpus", "resolution", "mutex_profile_rate")


class BadResult(Exception):
    pass


def load(setting):
    runs = []
    for path in sorted(glob.glob(os.path.join(RESULTS, setting, "run*.json"))):
        with open(path, encoding="utf-8") as f:
            d = json.load(f)
        d["_file"] = os.path.relpath(path, HERE).replace(os.sep, "/")
        problem = runcheck.provenance_problem(d)
        if problem:
            raise BadResult(f"{d['_file']}: {problem}")
        runs.append(d)
    for d in runs[1:]:
        for key in SHARED:
            if d["config"][key] != runs[0]["config"][key]:
                raise BadResult(f"{d['_file']}: {key} differs from run 1's in the same setting")
        if any(d["server"]["info"][k] != runs[0]["server"]["info"][k] for k in SHARED_SERVER):
            raise BadResult(f"{d['_file']}: the server's settings differ from run 1's in the same setting")
    return runs


def failed(setting):
    """Runs that left no result (baseline.sh records them, and they count as invalid)."""
    return len(glob.glob(os.path.join(RESULTS, setting, "run*.json.failed")))


def window(run):
    """The measured seconds of a run."""
    return seconds(run["config"]["duration"]) - seconds(run["config"]["warmup"])


def valid(runs):
    return [r for r in runs if r["valid"]]


def med(values):
    values = [v for v in values if v is not None]
    return statistics.median(values) if values else None


def server_p(run, stream, q="p99"):
    side = run["streams"][stream].get("server_side")
    return side[q]["estimate_ms"] if side and side.get("count") else None


def client_p(run, stream, q="p99_ms"):
    s = run["streams"][stream]
    return s["latency_from_scheduled"][q] if s["latency_from_scheduled"]["count"] else None


def fmt(x, digits=2):
    if x is None:
        return "n/a"
    if abs(x) >= 100:
        return f"{x:.0f}"
    return f"{x:.{digits}f}"


def describe(run):
    """The settings that must be stated beside every number."""
    c, info = run["config"], run["server"]["info"]
    return {
        "batch": c["batch_size"],
        "server_cpus": info["cpus"],
        "generator_cpus": run["cpu_affinity"],
        "resolution": info["resolution"],
        "arrivals": c["arrivals"],
        "mutex_profile_rate": info["mutex_profile_rate"],
        "commit": run["git_commit"][:7],
    }


def spread(values):
    values = [v for v in values if v is not None]
    return [min(values), max(values)] if values else None


def setting_row(name):
    runs = load(name)
    ok = valid(runs)
    row = {"setting": name, "runs": len(runs) + failed(name), "valid_runs": len(ok), "failed_runs": failed(name)}
    if runs:
        row.update(describe(runs[0]))
        row["config"] = {k: runs[0]["config"][k] for k in
                         ("update_rate_per_sec", "query_rate_per_sec", "k", "duration", "warmup")}
        row["config"]["seeds"] = [r["config"]["seed"] for r in runs]
        row["commits"] = sorted({r["git_commit"] for r in runs})
        row["invalid_because"] = [p for r in runs for p in r["invalid_because"]]
        row["update_bound_hits"] = sum(r["streams"][UPD]["in_flight_bound_hits"] for r in runs)
        row["update_calls_measured"] = [r["streams"][UPD]["server_side"]["count"]
                                        if r["streams"][UPD].get("server_side") else 0 for r in runs]
    # Latencies and rates: medians of the valid runs only. The share sent and the
    # generator's lag: medians of every run, because an invalid run's are what show why.
    for stream, key in ((UPD, "update"), (QRY, "query")):
        for q, cq in (("p50", "p50_ms"), ("p99", "p99_ms"), ("p99_9", "p99_9_ms")):
            row[f"{key}_server_{q}"] = med(server_p(r, stream, q) for r in ok)
            row[f"{key}_client_{q}"] = med(client_p(r, stream, cq) for r in ok)
            row[f"{key}_server_{q}_range"] = spread(server_p(r, stream, q) for r in ok)
            row[f"{key}_client_{q}_range"] = spread(client_p(r, stream, cq) for r in ok)
        row[f"{key}_shares"] = [r["streams"][stream]["rates"]["achieved_share"] for r in runs]
        row[f"{key}_achieved_per_sec"] = med(r["streams"][stream]["rates"]["achieved_per_sec"] for r in ok)
        row[f"{key}_share"] = med(r["streams"][stream]["rates"]["achieved_share"] for r in runs)
        row[f"{key}_lag_p99"] = med(r["streams"][stream]["generator_lag"]["p99_ms"] for r in runs)
    row["updates_applied_per_sec"] = med(
        r["server"]["updates"].get("applied", 0) / window(r) for r in ok)
    return row


def overhead(rows):
    out = []
    for cpus, on, off in (("2", "lock-2cpu-queries", "overhead-2cpu-queries-noprof"),
                          ("4", "lock-4cpu-queries", "overhead-4cpu-queries-noprof")):
        a, b = rows[on], rows[off]
        if cpus == "4":  # one run each way on the normal CPUs: compare run 1 with run 1
            ra, rb = (load(on) or [None])[0], (load(off) or [None])[0]
            if not (ra and rb and ra["valid"] and rb["valid"]):
                out.append({"cpus": cpus, "verdict": "incomplete: run 1 is missing or invalid on a side"})
                continue
            pairs = {k: (server_p(ra, s), server_p(rb, s)) for k, s in (("update", UPD), ("query", QRY))}
            basis = "run 1 with the profile against run 1 without"
        else:  # three runs each way: compare the medians
            if a["valid_runs"] < 3 or b["valid_runs"] < 3:
                out.append({"cpus": cpus, "verdict": "incomplete: fewer than three valid runs on a side"})
                continue
            pairs = {k: (a[f"{k}_server_p99"], b[f"{k}_server_p99"]) for k in ("update", "query")}
            basis = "medians of three valid runs each way"
        if any(None in p for p in pairs.values()):
            out.append({"cpus": cpus, "verdict": "incomplete: a server time is missing"})
            continue
        verdicts = {"basis": basis}
        for k, (with_p, without_p) in pairs.items():
            diff = abs(with_p - without_p)
            limit = max(OVERHEAD_SHARE * without_p, OVERHEAD_FLOOR_MS)
            verdicts[k] = {"with_ms": with_p, "without_ms": without_p, "diff_ms": diff,
                           "limit_ms": limit, "small": diff < limit}
        small = all(verdicts[k]["small"] for k in ("update", "query"))
        out.append({"cpus": cpus, "verdict": "small" if small else "not small", **verdicts})
    return out


def lock_rule(rows):
    out = []
    for cpus in ("2", "4"):
        w, wo = rows[f"lock-{cpus}cpu-queries"], rows[f"lock-{cpus}cpu-noqueries"]
        r = {"cpus": cpus, "with": w, "without": wo}
        if w["runs"] < 3 or wo["runs"] < 3:
            r["verdict"] = "inconclusive: fewer than three runs on a side"
            out.append(r)
            continue
        # Held-back updates make the whole rule inconclusive for the setting (decided on
        # 2026-12-21): the server's times are then too low, and the share sent is the
        # generator's limit as much as the server's.
        if w["update_bound_hits"] or wo["update_bound_hits"]:
            r["verdict"] = "inconclusive: updates were held back by the in-flight limit"
            out.append(r)
            continue
        # Condition 1 is about the share of updates sent, so it reads every run: a run that
        # sends under 99% is invalid by definition, and must still count here.
        r["condition_1"] = w["update_share"] < 0.99 <= wo["update_share"]
        # Condition 2 reads the server's times, which only valid runs with enough calls give.
        why = None
        if w["valid_runs"] < 3 or wo["valid_runs"] < 3:
            why = "fewer than three valid runs on a side"
        elif min(w["update_calls_measured"] + wo["update_calls_measured"]) < MIN_UPDATE_CALLS:
            why = f"a run had fewer than {MIN_UPDATE_CALLS} update calls"
        else:
            r["ratio"] = w["update_server_p99"] / wo["update_server_p99"]
            r["condition_2"] = r["ratio"] > LOCK_RATIO and w["update_server_p99"] > LOCK_FLOOR_MS
        if r["condition_1"]:
            r["verdict"] = "triggers (condition 1: updates don't keep up)"
        elif why:
            r["verdict"] = "inconclusive: " + why
        elif r["condition_2"]:
            r["verdict"] = "triggers (condition 2: updates much slower)"
        else:
            r["verdict"] = "does not trigger"
        out.append(r)
    return out


def main():
    try:
        return summarize()
    except BadResult as e:
        print(f"summarize.py: {e}", file=sys.stderr)
        return 1


def summarize():
    names = sorted(d for d in os.listdir(RESULTS) if os.path.isdir(os.path.join(RESULTS, d)))
    rows = {n: setting_row(n) for n in names}
    commits = sorted({r["git_commit"] for n in names for r in load(n)})
    report = {"rows": rows, "commits": commits}
    need = ("lock-2cpu-queries", "overhead-2cpu-queries-noprof", "lock-2cpu-noqueries",
            "lock-4cpu-queries", "overhead-4cpu-queries-noprof", "lock-4cpu-noqueries")
    if all(n in rows for n in need):
        report["overhead"] = overhead(rows)
        report["lock_rule"] = lock_rule(rows)
    with open(os.path.join(RESULTS, "summary.json"), "w", encoding="utf-8", newline="\n") as f:
        json.dump(report, f, indent=2, sort_keys=True)
        f.write("\n")
    with open(os.path.join(RESULTS, "summary.md"), "w", encoding="utf-8", newline="\n") as f:
        f.write(markdown(report))
    print(f"{len(names)} settings, {sum(r['runs'] for r in rows.values())} runs, from commits {', '.join(c[:7] for c in commits)}")


def share(x):
    """A share as a percentage, rounded down, so that 98.999% never shows as 99%."""
    return "n/a" if x is None else f"{math.floor(x * 10000) / 100:.2f}%"


def shares(xs):
    return ", ".join(share(x) for x in xs)


def span(r, key):
    v = r.get(key + "_range")
    return f"{fmt(v[0])}–{fmt(v[1])}" if v else "n/a"


def markdown(rep):
    rows = rep["rows"]
    L = ["# Phase 0 baseline: summary", "",
         "Generated by `bench/summarize.py` from the result files beside it; don't edit by hand.",
         "Latencies, rates and applied updates are medians of the valid runs, with the range of",
         "the valid runs where shown; the share sent is each run's, and the generator's lag the",
         "median of every run, valid or not. Times are in ms. Server times are `indexd`'s own,",
         "estimated within histogram buckets about 19% wide; client times are the generator's,",
         "from each request's scheduled time.", "",
         "Runs from commits: " + ", ".join(f"`{c[:7]}`" for c in rep["commits"]), ""]

    def table(title, names, cols):
        L.extend([f"## {title}", "", "| " + " | ".join(c[0] for c in cols) + " |",
                  "|" + "---|" * len(cols)])
        for n in names:
            if n in rows:
                L.append("| " + " | ".join(str(c[1](rows[n])) for c in cols) + " |")
        L.append("")

    base = [("Setting", lambda r: r["setting"]), ("Valid runs", lambda r: f'{r["valid_runs"]} of {r["runs"]}'),
            ("Batch", lambda r: r.get("batch", "")), ("Server CPUs", lambda r: r.get("server_cpus", "")),
            ("Resolution", lambda r: r.get("resolution", ""))]
    query = [("Query p50", lambda r: fmt(r["query_client_p50"])), ("Query p99", lambda r: fmt(r["query_client_p99"])),
             ("Query p99 range", lambda r: span(r, "query_client_p99")),
             ("Query p99.9", lambda r: fmt(r["query_client_p99_9"])),
             ("Server query p99", lambda r: fmt(r["query_server_p99"])),
             ("Server query p99 range", lambda r: span(r, "query_server_p99")),
             ("Update p99", lambda r: fmt(r["update_client_p99"])),
             ("Server update p99", lambda r: fmt(r["update_server_p99"]))]
    table("Query latency by k (10,000 updates/s, 2,000 queries/s)", ["k1", "k5", "k10", "k50"],
          base + [("k", lambda r: r["config"]["k"])] + query)
    table("Queries without updates, and random arrivals (k = 10)", ["k10", "noupdates-k10", "poisson-k10"],
          base + [("Arrivals", lambda r: r.get("arrivals", "")),
                  ("Updates/s", lambda r: r["config"]["update_rate_per_sec"])] + query)
    table("Index resolution (k = 10)", ["res8-k10", "k10", "res10-k10"], base + query)
    steps = sorted((n for n in rows if n.startswith("updates-")), key=lambda n: int(n.split("-")[1]))
    table("Update rate in steps (2,000 queries/s, k = 10)", ["k10"] + steps,
          base + [("Updates/s asked", lambda r: r["config"]["update_rate_per_sec"]),
                  ("Applied/s (server)", lambda r: fmt(r["updates_applied_per_sec"], 0)),
                  ("Update calls sent, each run", lambda r: shares(r["update_shares"])),
                  ("Update p99", lambda r: fmt(r["update_client_p99"])),
                  ("Server update p99", lambda r: fmt(r["update_server_p99"])),
                  ("Generator lag p99", lambda r: fmt(r["update_lag_p99"])),
                  ("Failed runs", lambda r: r["failed_runs"]),
                  ("Why invalid", lambda r: "; ".join(r.get("invalid_because", [])) or "")])
    if "overhead" in rep:
        L.extend(["## Profiling overhead (server p99, 10,000 updates/s, 2,000 queries/s, k = 10)", "",
                  "| Server CPUs | Compared | Stream | With profile | Without | Difference | Small if under | Verdict |",
                  "|---|---|---|---|---|---|---|---|"])
        for o in rep["overhead"]:
            if "update" not in o:
                L.append(f'| {o["cpus"]} | | | | | | | {o["verdict"]} |')
            for k in ("update", "query"):
                if k in o:
                    v = o[k]
                    L.append(f'| {o["cpus"]} | {o["basis"]} | {k} | {fmt(v["with_ms"], 3)} | {fmt(v["without_ms"], 3)} | '
                             f'{fmt(v["diff_ms"], 3)} | {fmt(v["limit_ms"])} | {"small" if v["small"] else "not small"} |')
        L.append("")
        L.extend(["## The lock rule (server update p99, 10,000 updates/s, batches of 100)", "",
                  "| Server CPUs | Without queries | With queries | Ratio | Generator p99 without / with | Updates sent with queries, each run | Verdict |",
                  "|---|---|---|---|---|---|---|"])
        for r in rep["lock_rule"]:
            w, wo = r["with"], r["without"]
            L.append(f'| {r["cpus"]} | {fmt(wo["update_server_p99"])} | {fmt(w["update_server_p99"])} | '
                     f'{fmt(r.get("ratio"))} | {fmt(wo["update_client_p99"])} / {fmt(w["update_client_p99"])} | '
                     f'{shares(w["update_shares"])} | {r["verdict"]} |')
        L.append("")
    return "\n".join(L) + "\n"


if __name__ == "__main__":
    sys.exit(main())
