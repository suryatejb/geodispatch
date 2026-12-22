"""Summarise the Phase 0 baseline from its result files.

    python bench/summarize.py

Reads bench/results/phase0/<setting>/run*.json and writes bench/results/phase0/summary.md
(the tables) and summary.json (the same numbers, for the charts). Only valid runs count
towards a median; every table says how many there were. Nothing here is measured: it only
reads what the runs saved.
"""

import glob
import json
import os
import re
import statistics
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
RESULTS = os.path.join(HERE, "results", "phase0")

# The rules written down before the runs (docs/engineering-notes.md, 2026-12-21 and 22).
LOCK_RATIO = 3.0  # update p99 with queries over this many times the p99 without them
LOCK_FLOOR_MS = 5.0  # ... and above this
OVERHEAD_SHARE = 0.10  # profiling is "small" if it changes a p99 by less than 10%
OVERHEAD_FLOOR_MS = 0.1  # ... or 0.1 ms, whichever is larger
MIN_UPDATE_CALLS = 5000  # per run of the lock rule

UPD, QRY = "UpdateLocations", "FindNearest"
COMMIT = re.compile(r"[0-9a-f]{40}")
NO_FAULTS = "none (built without faultinject)"


class BadResult(Exception):
    pass


def check_provenance(d, path):
    """A result counts only if both programs were built from one clean commit, without faults."""
    gen, srv = d.get("git_commit", ""), d.get("server", {}).get("info", {})
    if not COMMIT.fullmatch(gen):
        raise BadResult(f"{path}: the generator's commit is {gen!r}, not a clean commit")
    if srv.get("git_commit") != gen:
        raise BadResult(f"{path}: the server's commit {srv.get('git_commit')!r} is not the generator's {gen!r}")
    if srv.get("faults") != NO_FAULTS:
        raise BadResult(f"{path}: the server was built with fault injection ({srv.get('faults')!r})")


def load(setting):
    runs = []
    for path in sorted(glob.glob(os.path.join(RESULTS, setting, "run*.json"))):
        with open(path, encoding="utf-8") as f:
            d = json.load(f)
        d["_file"] = os.path.relpath(path, HERE).replace(os.sep, "/")
        check_provenance(d, d["_file"])
        runs.append(d)
    return runs


def seconds(go_duration):
    """Seconds in a Go duration string such as "1m10s" or "500ms"."""
    total, units = 0.0, {"h": 3600, "m": 60, "s": 1, "ms": 1e-3, "us": 1e-6, "µs": 1e-6, "ns": 1e-9}
    for number, unit in re.findall(r"([0-9.]+)(h|ms|us|µs|ns|m|s)", go_duration):
        total += float(number) * units[unit]
    return total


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


def setting_row(name):
    runs = load(name)
    ok = valid(runs)
    row = {"setting": name, "runs": len(runs), "valid_runs": len(ok)}
    if runs:
        row.update(describe(runs[0]))
        row["config"] = {k: runs[0]["config"][k] for k in
                         ("update_rate_per_sec", "query_rate_per_sec", "k", "duration", "warmup", "seed")}
        row["invalid_because"] = [p for r in runs for p in r["invalid_because"]]
        row["update_bound_hits"] = sum(r["streams"][UPD]["in_flight_bound_hits"] for r in runs)
        row["update_calls_measured"] = [r["streams"][UPD]["server_side"]["count"]
                                        if r["streams"][UPD].get("server_side") else 0 for r in runs]
    for stream, key in ((UPD, "update"), (QRY, "query")):
        for q, cq in (("p50", "p50_ms"), ("p99", "p99_ms"), ("p99_9", "p99_9_ms")):
            row[f"{key}_server_{q}"] = med(server_p(r, stream, q) for r in ok)
            row[f"{key}_client_{q}"] = med(client_p(r, stream, cq) for r in ok)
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
        if not a["valid_runs"] or not b["valid_runs"]:
            out.append({"cpus": cpus, "verdict": "incomplete"})
            continue
        if cpus == "4":  # one run each way on the normal CPUs: compare run 1 with run 1
            ra, rb = load(on)[0], load(off)[0]
            if not (ra["valid"] and rb["valid"]):
                out.append({"cpus": cpus, "verdict": "incomplete: run 1 is invalid on a side"})
                continue
            pairs = {k: (server_p(ra, s), server_p(rb, s)) for k, s in (("update", UPD), ("query", QRY))}
        else:
            pairs = {k: (a[f"{k}_server_p99"], b[f"{k}_server_p99"]) for k in ("update", "query")}
        verdicts = {}
        for k, (with_p, without_p) in pairs.items():
            diff = abs(with_p - without_p)
            limit = max(OVERHEAD_SHARE * without_p, OVERHEAD_FLOOR_MS)
            verdicts[k] = {"with_ms": with_p, "without_ms": without_p, "diff_ms": diff,
                           "limit_ms": limit, "small": diff < limit}
        out.append({"cpus": cpus, "verdict": "small" if all(v["small"] for v in verdicts.values()) else "not small",
                    **verdicts})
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
        # Condition 1 is about the share of updates sent, so it reads every run: a run that
        # sends under 99% is invalid by definition, and must still count here.
        r["condition_1"] = w["update_share"] < 0.99 and wo["update_share"] >= 0.99
        # Condition 2 reads the server's times, which only valid, unthrottled runs give.
        if w["valid_runs"] < 3 or wo["valid_runs"] < 3:
            why = "fewer than three valid runs on a side"
        elif w["update_bound_hits"] or wo["update_bound_hits"]:
            why = "updates were held back by the in-flight limit"
        elif min(w["update_calls_measured"] + wo["update_calls_measured"]) < MIN_UPDATE_CALLS:
            why = f"a run had fewer than {MIN_UPDATE_CALLS} update calls"
        else:
            why = None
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


def markdown(rep):
    rows = rep["rows"]
    L = ["# Phase 0 baseline: summary", "",
         "Generated by `bench/summarize.py` from the result files beside it; don't edit by hand.",
         "Medians of the valid runs. Server times are `indexd`'s own (bucket estimates); client times",
         "are the generator's, from each request's scheduled time. All in ms.", "",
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
             ("Query p99.9", lambda r: fmt(r["query_client_p99_9"])),
             ("Server query p99", lambda r: fmt(r["query_server_p99"])),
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
                  ("Update calls sent", lambda r: fmt(100 * r["update_share"], 1) + "%" if r["update_share"] is not None else "n/a"),
                  ("Update p99", lambda r: fmt(r["update_client_p99"])),
                  ("Server update p99", lambda r: fmt(r["update_server_p99"])),
                  ("Generator lag p99", lambda r: fmt(r["update_lag_p99"])),
                  ("Why invalid", lambda r: "; ".join(sorted(set(r.get("invalid_because", []))))[:160] or "")])
    if "overhead" in rep:
        L.extend(["## Profiling overhead (server p99, 10,000 updates/s, 2,000 queries/s, k = 10)", "",
                  "| Server CPUs | Stream | With profile | Without | Difference | Small if under | Verdict |",
                  "|---|---|---|---|---|---|---|"])
        for o in rep["overhead"]:
            for k in ("update", "query"):
                if k in o:
                    v = o[k]
                    L.append(f'| {o["cpus"]} | {k} | {fmt(v["with_ms"])} | {fmt(v["without_ms"])} | '
                             f'{fmt(v["diff_ms"])} | {fmt(v["limit_ms"])} | {"small" if v["small"] else "not small"} |')
        L.append("")
        L.extend(["## The lock rule (server update p99, 10,000 updates/s, batches of 100)", "",
                  "| Server CPUs | Without queries | With queries | Ratio | Generator p99 without / with | Updates sent with queries | Verdict |",
                  "|---|---|---|---|---|---|---|"])
        for r in rep["lock_rule"]:
            w, wo = r["with"], r["without"]
            L.append(f'| {r["cpus"]} | {fmt(wo["update_server_p99"])} | {fmt(w["update_server_p99"])} | '
                     f'{fmt(r.get("ratio"))} | {fmt(wo["update_client_p99"])} / {fmt(w["update_client_p99"])} | '
                     f'{fmt(100 * w["update_share"], 1) if w["update_share"] is not None else "n/a"}% | {r["verdict"]} |')
        L.append("")
    return "\n".join(L) + "\n"


if __name__ == "__main__":
    sys.exit(main())
