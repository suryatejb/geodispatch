"""The Phase 1 measurements: their settings, the checks a run must pass, and the summary.

    python3 bench/summarize_phase1.py --settings        # one line per setting: name, then assignd flags | assignload flags
    python3 bench/summarize_phase1.py --placement       # the replicas' CPU lists, then the generator's
    python3 bench/summarize_phase1.py --check <runN.json> <setting>
    python3 bench/summarize_phase1.py --attempts <root> [<reported> [<folder>]]  # every whole call's attempt
    python3 bench/summarize_phase1.py [results dir]     # writes summary.md and summary.json there

The rules were written down before the runs, in
docs/notes/2026-12-24-phase-1-measurements-decided-before-the-runs.md. A run counts only
if every check below passes; a setting is reported only if all three of its runs count.
Beside each runN.json, bench/phase1.sh writes runN.status: how tools/assigntest.sh ended
("exit 0" if it ended cleanly). A run without "exit 0" there does not count. It also
writes runN.memory: the memory available before the run, and where that figure came from.
A run whose figure did not come from /proc/meminfo (a test's hook) does not count.
"""

import json
import os
import re
import statistics
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from runcheck import provenance_problem, same  # noqa: E402

RATES = (250, 500, 1000, 2000)
RUNS = 3
DURATION, WARMUP = "70s", "10s"
# 8,000 vehicles and 4,096 assigns in flight, so that the generator is not what stops a run
# at 2,000 assigns/s: by Little's law that many in flight allows about 2 s per assign, and
# that many vehicles about 4 s per ride (its assign and its complete). See the notes.
VEHICLES, MAX_IN_FLIGHT = 8000, 4096
COMMON = ["-duration", DURATION, "-warmup", WARMUP, "-vehicles", str(VEHICLES), "-max-in-flight", str(MAX_IN_FLIGHT),
          "-arrivals", "even"]
# Where each replica and the generator run (taskset); each replica has GOMAXPROCS 2.
REPLICA_CPUS, LOADGEN_CPUS = ("0-1", "2-3", "4-5"), "6-9"
COMMIT = "geodispatch_commit_duration_seconds"
SNAPSHOT = "geodispatch_snapshot_duration_seconds"
LEADER = "geodispatch_raft_is_leader"
TARGET_RATE, TARGET_SHARE = 500, 0.99
# The bound on assign latency that the throughput figure and the target keep to: in every
# run, the generator's assign p99 under it. The outline sets none; this one is provisional
# (the notes give the reason), and the owner decides on it.
LATENCY_P99_LIMIT_MS = 500
# Beside every number these scripts write.
LIMITS = ("One machine (its kernel, CPU and memory are under \"Where they ran\"), one shard: the three replicas and "
          "the generator share its CPUs (pinned apart, but to virtual CPUs, which may share physical cores), all three replicas' logs sync to one shared disk, and every "
          "message goes over loopback, so there is no network delay. Separate machines would give other numbers.")
# The only file system the replicas' data directories may be on, as findmnt names it.
DATA_FS = "ext4"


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


def status_path(path):
    return path[:-len(".json")] + ".status"


def read_status(path):
    """How tools/assigntest.sh ended for the run whose result is at <path>, or None if not recorded."""
    try:
        with open(status_path(path), encoding="utf-8") as f:
            return f.read().strip()
    except OSError:
        return None


# How bench/phase1.sh writes the status of a run it stopped on because the Go set-up changed
# during it or was refused after it (bench/check_phase1_results.sh matches the same form).
GO_STOP = re.compile(r"exit -?\d+; (the Go set-up (?:changed during the run|after the run was refused or could "
                     r"not be read; see \S+ in the evidence folder))")


def memory_problem(path):
    """Why the memory figure recorded before the run whose result is at <path> can't stand
    for the machine's, or None: it must come from /proc/meminfo."""
    try:
        with open(path[:-len(".json")] + ".memory", encoding="utf-8") as f:
            m = f.read().strip()
    except OSError:
        m = ""
    if not m.endswith(", from /proc/meminfo"):
        return f"the memory figure before the run is not from /proc/meminfo: {m or 'not recorded'}"
    return None


def run_problem(d, setting, run, status):
    """Why a result can't count as run <run> of <setting>, or None. <status> is its runN.status."""
    server_flags, loadgen_flags = settings()[setting]
    problem = provenance_problem(d)
    if problem:
        return problem
    if d.get("valid") is not True:
        return f"the run is invalid: {d.get('invalid_because')}"
    if status is not None and status.startswith("exit 0; "):
        # The script ended cleanly, but a check after it refused the run (phase1.sh adds why).
        return f"the run does not count: {status[len('exit 0; '):]}"
    if status != "exit 0":
        return f"tools/assigntest.sh did not end cleanly: {status or 'no exit status recorded'}"
    info = d["server"]["info"]
    want = {**SERVER_DEFAULTS, "server": "assignd", "batch": server_flags[0].split("=")[1]}
    for k, v in want.items():
        if info.get(k) != v:
            return f"the server's {k} is {info.get(k)!r}, not {v!r}"
    if info.get("cpus") not in REPLICA_CPUS or info.get("gomaxprocs") != "2":
        return f"the leader ran on CPUs {info.get('cpus')!r} with GOMAXPROCS {info.get('gomaxprocs')!r}, not one of {REPLICA_CPUS} with 2"
    if d.get("cpu_affinity") != LOADGEN_CPUS:
        return f"the generator ran on CPUs {d.get('cpu_affinity')!r}, not {LOADGEN_CPUS!r}"
    fs = re.search(r"replica data directories on (\S+) ", d["config"].get("note", ""))
    if not fs or fs.group(1) != DATA_FS:
        return f"the replicas' data directories were not on {DATA_FS}: {fs.group(1) if fs else 'not recorded'}"
    if d["server"].get("gauges", {}).get(LEADER) != {"start": 1, "end": 1}:
        return f"the target did not lead through the window: {d['server'].get('gauges', {}).get(LEADER)}"
    flags = loadgen_flags + ["-seed", str(run)]
    for i in range(0, len(flags), 2):
        field = CONFIG_FIELDS[flags[i]]
        if not same(flags[i + 1], d["config"].get(field)):
            return f"{field} is {d['config'].get(field)!r}, not {flags[i + 1]!r}"
    if d["server"].get("histograms", {}).get(COMMIT, {}).get("count", 0) <= 0:
        return "the server reported no commit times"
    figures(d)  # every field the summary reads is there
    return None


def ok_per_sec(d):
    """The assigns scheduled in the measured window and answered OK, per second of the window.
    latency_from_scheduled counts every measured assign: those answered OK, those answered
    with an error, and the censored ones (sent and never answered, or never sent). The
    per-second counts by arrival are not used: the replies of the drain, after the window,
    all land in its last second."""
    a = d["assign"]
    length = int(DURATION[:-1]) - int(WARMUP[:-1])
    return (a["latency_from_scheduled"]["count"] - sum(a["errors"].values()) - a["censored"]) / length


# The top of the generator's latency histograms (internal/loadgen/stats.go, histHigh):
# a longer value is recorded at it. Clamping keeps the order of values, so only an assign
# quantile that reads the top is a lower bound because of it.
HIST_TOP_MS = 60_000.0
# A run's censored assigns, as a share of its measured ones, up to which the recorded
# p99.9 bounds the true p99 from above: the uncensored values are exact, and at least
# 99.9% of the recorded values are at or under the p99.9, so with at most 0.9% censored,
# at least 99% of the true values are at or under it.
CENSORED_SHARE_FOR_A_P99_BOUND = 0.009


def assign_lower_bounds(a):
    """The assign quantiles (keys of figures()) that are only lower bounds: every one, if the
    run has a censored assign (recorded with the time it had waited when the run gave up on
    it), and otherwise those that read the histogram's top."""
    lat, censored = a["latency_from_scheduled"], a.get("censored", 0)
    return [key for key, q in (("assign_p50_ms", "p50_ms"), ("assign_p99_ms", "p99_ms"), ("assign_p99_9_ms", "p99_9_ms"))
            if censored or lat.get(q, 0) >= HIST_TOP_MS]


def assign_p99_upper_bound(a):
    """An upper bound of the true assign p99, from what the run recorded, or None: the p99
    itself when it is exact; the p99.9 when the censored assigns are at most
    CENSORED_SHARE_FOR_A_P99_BOUND of the measured ones and the p99.9 is under the
    histogram's top."""
    lat, censored = a["latency_from_scheduled"], a.get("censored", 0)
    if not censored and lat["p99_ms"] < HIST_TOP_MS:
        return lat["p99_ms"]
    if censored <= CENSORED_SHARE_FOR_A_P99_BOUND * lat["count"] and lat["p99_9_ms"] < HIST_TOP_MS:
        return lat["p99_9_ms"]
    return None


def figures(d):
    """The numbers one run gives. A server-side quantile past the histogram's last bucket has
    no upper bound: its estimate is only a lower bound, and is listed in "lower_bounds". So
    are the assign quantiles that assign_lower_bounds() names (a counted run can have up to
    1% of its schedule unsent, so censored). "assign_p99_upper_ms" is an upper bound of the
    assign p99, or None; it need not be under the latency limit (over_latency_limit())."""
    a, h = d["assign"], d["server"]["histograms"]
    snap = h.get(SNAPSHOT, {"count": 0})
    out = {
        "ok_assigns_per_sec": ok_per_sec(d),
        "assign_p50_ms": a["latency_from_scheduled"]["p50_ms"],
        "assign_p99_ms": a["latency_from_scheduled"]["p99_ms"],
        "assign_p99_9_ms": a["latency_from_scheduled"]["p99_9_ms"],
        "commit_count": h[COMMIT]["count"],
        "snapshots": snap["count"],
    }
    out["assign_p99_upper_ms"] = assign_p99_upper_bound(a)
    lower = assign_lower_bounds(a)
    for key, hist, q in (("commit_p50_ms", h[COMMIT], "p50"), ("commit_p99_ms", h[COMMIT], "p99"),
                         ("snapshot_p50_ms", snap, "p50"), ("snapshot_p99_ms", snap, "p99")):
        if not hist["count"]:
            out[key] = None
            continue
        out[key] = hist[q]["estimate_ms"]
        if "high_ms" in hist[q] and hist[q]["high_ms"] is None:
            lower.append(key)
    out["lower_bounds"] = lower
    return out


def note_machine(note):
    """The part of a run's note that describes the machine, without the per-run parts."""
    return note.split("; leader:")[0]


def summarize(results):
    """The summary of a results folder: results/<setting>/runN.json and runN.status."""
    out = {"settings": {}, "problems": [], "machine": "", "limits": LIMITS}
    for key, name in (("evidence_folder", "evidence-folder"), ("go_setup", "go-setup")):
        try:
            with open(os.path.join(results, name), encoding="utf-8") as f:
                out[key] = f.read().strip()
        except OSError:
            out[key] = ""
    notes, commits = set(), set()
    measured_on = {}  # a not-counted run's problem, by its start, to the commit, machine, Go and Go stop it ran with
    for setting in settings():
        runs, counted, problems = [], [], []
        for run in range(1, RUNS + 1):
            path = os.path.join(results, setting, f"run{run}.json")
            status = read_status(path)
            d = None
            try:
                with open(path, encoding="utf-8") as f:
                    d = json.load(f)
                problem = run_problem(d, setting, run, status) or memory_problem(path)
                if not problem:
                    runs.append(figures(d))
                    counted.append(run)
            except FileNotFoundError:
                problem = "no result" + (f" ({status})" if status else "")
            except (OSError, ValueError, KeyError, TypeError, AttributeError) as e:
                # The type only: an OSError's text holds the file's absolute path.
                problem = f"unreadable result: {type(e).__name__}"
            if problem:
                try:  # what it measured, labelled as not counting
                    problem += f"; {ok_per_sec(d):.1f} assigns/s answered OK in the window, not counted"
                except (KeyError, TypeError, IndexError, ValueError, AttributeError):
                    pass
                try:  # its latency too, so that the curve's end past the counted rates is not lost
                    problem += "; " + not_counted_latency(d["assign"])
                except (KeyError, TypeError, IndexError, ValueError, AttributeError):
                    pass
                if isinstance(d, dict) and "not counted" in problem:
                    note = d.get("config", {}).get("note", "") if isinstance(d.get("config"), dict) else ""
                    full = str(d.get("git_commit") or "not recorded")
                    go_stop = GO_STOP.fullmatch(status or "")
                    measured_on[f"{setting} run {run}: "] = (full[:12], note_machine(note) if isinstance(note, str) and note else "",
                                                              full, str(d.get("go_version") or ""),
                                                              go_stop.group(1) if go_stop else "")
                problems.append(f"{setting} run {run}: {problem}")
            else:
                notes.add(note_machine(d["config"].get("note", "")))
                commits.add(d["git_commit"])
        out["problems"] += problems
        # Every counted run's latency, by its number, so that a setting not reported still
        # gives the latency of the runs it counted.
        counted_runs = [{"run": n, "assign_p50_ms": r["assign_p50_ms"], "assign_p99_ms": r["assign_p99_ms"],
                         "lower_bounds": [k for k in r["lower_bounds"] if k in ("assign_p50_ms", "assign_p99_ms")]}
                        for n, r in zip(counted, runs)]
        if problems:
            out["settings"][setting] = {"reported": False, "why": "a run did not count", "counted_runs": counted_runs}
            continue
        med = {k: statistics.median(r[k] for r in runs) for k in runs[0]
               if k != "lower_bounds" and all(r[k] is not None for r in runs)}
        # A median that may rest on a lower bound is marked as one.
        med["lower_bounds"] = sorted({k for r in runs for k in r["lower_bounds"]})
        out["settings"][setting] = {"reported": True, "median": med, "runs": runs, "counted_runs": counted_runs}
    if len(commits) > 1:
        out["problems"].append(f"the runs come from more than one commit: {sorted(commits)}")
        for v in out["settings"].values():
            v["reported"] = False
            v.setdefault("why", "the runs come from more than one commit")
    # Where the runs ran, as each recorded it (the replicas' and the generator's CPUs, the
    # kernel, the CPU model and the memory). Runs from more than one machine set-up (after
    # a kernel update between two calls, say) can't share a median or a machine line.
    machines = sorted(n for n in notes if n)
    if len(machines) > 1:
        out["problems"].append(f"the runs come from more than one machine set-up: {machines}")
        for v in out["settings"].values():
            v["reported"] = False
            v.setdefault("why", "the runs come from more than one machine set-up")
    out["machine"] = "; ".join(machines)
    # Runs from more than one commit or machine set-up can't be read together: the list of
    # counted runs of settings not reported leaves them out, and says so.
    out["mixed"] = len(commits) > 1 or len(machines) > 1
    if out["mixed"]:
        # Nor does summary.json keep them, as a reader could not tell which commit or
        # machine set-up each came from.
        for v in out["settings"].values():
            if v.pop("counted_runs", None):
                v["counted_runs_left_out"] = True
    # The figures of runs that did not count stay in the problems. Each is labelled with the
    # commit and machine set-up it was measured on when the runs are mixed, so that none is
    # read beside another as if they came from the same one; and, mixed or not, when it was
    # built from another commit than the counted runs (or no run counted), ran on another
    # machine set-up than theirs, was built with another Go version than the attempt's
    # set-up (with that version), or has the status of a run the runner stopped on for its
    # Go set-up (with that status, as the set-up may differ in more than the version): the
    # runner leaves such a run in the attempt when it stops on it, and its figures must not
    # be read as the attempt's.
    setup_go = (out.get("go_setup") or "").split()[2:3]
    for i, p in enumerate(out["problems"]):
        for start, (commit, machine, full, go, go_stop) in measured_on.items():
            if not p.startswith(start):
                continue
            other_go = bool(setup_go) and go != setup_go[0]
            other_machine = bool(machine) and machine not in notes
            if out["mixed"] or full not in commits or other_machine or other_go or go_stop:
                out["problems"][i] = p + (f" (measured on commit {commit}"
                                          + ((f", built with {go}" if go else ", Go not recorded") if other_go else "")
                                          + (f", {go_stop}" if go_stop else "")
                                          + f", {machine or 'machine set-up not recorded'})")
    out["commits"] = sorted(commits)
    # The highest rate at which every run counts and has its assign p99 under the latency
    # limit, at that rate and at every lower one; and what stopped it at the next rate up.
    out["highest_rate"], out["highest_rate_is_the_highest_tried"], out["stopped_at"] = {}, {}, {}
    for mode in ("on", "off"):
        best, stopped = None, None
        for rate in RATES:
            v = out["settings"][f"batch-{mode}-{rate}"]
            if not v["reported"]:
                stopped = (rate, v["why"])
                break
            if any(over_latency_limit(r) for r in v["runs"]):
                if any(r["assign_p99_ms"] is None or r["assign_p99_ms"] >= LATENCY_P99_LIMIT_MS for r in v["runs"]):
                    stopped = (rate, f"a run's assign p99 was not under {LATENCY_P99_LIMIT_MS} ms")
                else:
                    # The cause the first such run shows: no upper bound at all, or one (its
                    # p99.9: an exact p99 under the limit would have passed) not under the limit.
                    upper = next(r for r in v["runs"] if over_latency_limit(r))["assign_p99_upper_ms"]
                    cause = (f"censored assigns over {CENSORED_SHARE_FOR_A_P99_BOUND:.1%} of the measured ones, or a "
                             "reading at the histogram's top" if upper is None else
                             f"its upper bound, the p99.9, was {upper:g} ms")
                    stopped = (rate, f"a run's assign p99 was only a lower bound, with no upper bound under "
                                     f"{LATENCY_P99_LIMIT_MS} ms ({cause}), so not shown to be under it")
                break
            best = rate
        out["highest_rate"][mode] = best
        out["stopped_at"][mode] = stopped
        # If every rate counts, the group's throughput is at least the highest rate tried.
        out["highest_rate_is_the_highest_tried"][mode] = best == RATES[-1]
    target = out["settings"][f"batch-on-{TARGET_RATE}"]
    out["target"] = None if not target["reported"] else all(
        r["ok_assigns_per_sec"] >= TARGET_SHARE * TARGET_RATE and not over_latency_limit(r) for r in target["runs"])
    out["target_why"] = target_why(target)
    out["latency_p99_limit_ms"] = LATENCY_P99_LIMIT_MS
    # How many snapshots the counted runs took, as they took them, and the settings with a
    # run that took none (and so gave no snapshot time).
    counts = [r["snapshots"] for v in out["settings"].values() if v["reported"] for r in v["runs"]]
    out["snapshot_counts"] = [min(counts), max(counts)] if counts else None
    out["no_snapshot"] = [name for name, v in out["settings"].items()
                          if v["reported"] and any(r["snapshots"] == 0 for r in v["runs"])]
    return out


def not_counted_latency(a):
    """The assign p50 and p99 of a run that did not count, from its result's "assign" part,
    marked as not counted. The quantiles that assign_lower_bounds() names are marked as
    lower bounds ("≥")."""
    lat = a["latency_from_scheduled"]
    censored, beyond = a.get("censored", 0), a.get("values_beyond_histogram", 0)
    errors = sum(a.get("errors", {}).values())
    lower = assign_lower_bounds(a)
    p50, p99 = ("≥ " if k in lower else "" for k in ("assign_p50_ms", "assign_p99_ms"))
    pre = p50 or p99
    text = f"assign p50 / p99 {p50}{lat['p50_ms']:.2f} / {p99}{lat['p99_ms']:.2f} ms, not counted"
    # values_beyond_histogram counts values, not assigns: an assign answered past the
    # histogram's top is recorded in up to three of the generator's histograms.
    parts = [f"{n} {what}" for n, what in ((censored, "censored"), (errors, "answered with an error"),
                                           (beyond, "values past the histogram")) if n]
    if pre:
        parts.append("so these are lower bounds" if p50 and p99 else "so the marked one is a lower bound")
    return text + (f" ({', '.join(parts)})" if parts else "")


def target_why(target):
    """Why the target is not met or not reported, or None when it is met: the setting's
    reason when it is not reported, else each run that misses it, by its number, and how."""
    if not target["reported"]:
        return target["why"]
    numbers = [c["run"] for c in target.get("counted_runs", [])] or range(1, len(target["runs"]) + 1)
    why = []
    for n, r in zip(numbers, target["runs"]):
        if r["ok_assigns_per_sec"] < TARGET_SHARE * TARGET_RATE:
            why.append(f"run {n} answered {r['ok_assigns_per_sec']:.1f} assigns/s OK, under {TARGET_SHARE:.0%} of {TARGET_RATE}")
        if r.get("assign_p99_ms") is None or r["assign_p99_ms"] >= LATENCY_P99_LIMIT_MS:
            why.append(f"run {n}'s assign p99 was not under {LATENCY_P99_LIMIT_MS} ms")
        elif over_latency_limit(r):
            why.append(f"run {n}'s assign p99 was only a lower bound, with no upper bound under {LATENCY_P99_LIMIT_MS} ms")
    return "; ".join(why) or None


def over_latency_limit(r):
    """Whether a counted run's assign p99 is not shown to be under LATENCY_P99_LIMIT_MS: a
    p99 the generator could not give is not under it, and neither is a lower bound without
    an upper bound under the limit (assign_p99_upper_bound()), whose true value may be over
    it. This is the owner's stricter reading: a p99 that is only a lower bound does not
    count as under the limit."""
    p99 = r.get("assign_p99_ms")
    if p99 is None or p99 >= LATENCY_P99_LIMIT_MS:
        return True
    if "assign_p99_ms" in r.get("lower_bounds", []):
        upper = r.get("assign_p99_upper_ms")
        return upper is None or upper >= LATENCY_P99_LIMIT_MS
    return False


def series(summary, mode, key):
    """(rates, values) of a mode's reported settings, from the lowest rate up to the first
    that is not reported: a chart's line stops at the first rate where a run did not count
    (a setting above it that counted is in the table, not on the chart). The line goes on
    past the latency limit, so it can reach a rate above the throughput figure;
    over_limit() gives the points to mark."""
    xs, ys = [], []
    for rate in RATES:
        v = summary["settings"].get(f"batch-{mode}-{rate}", {})
        if not v.get("reported"):
            break
        if key in v["median"]:
            xs.append(rate)
            ys.append(v["median"][key])
    return xs, ys


def over_limit(summary, mode, key):
    """(rates, values) of the points of series() at which a run's assign p99 was not shown to
    be under the latency limit (over it, or a lower bound without an upper bound under it:
    over_latency_limit()): the charts draw them hollow."""
    xs, ys = [], []
    for x, y in zip(*series(summary, mode, key)):
        if any(over_latency_limit(r) for r in summary["settings"][f"batch-{mode}-{x}"]["runs"]):
            xs.append(x)
            ys.append(y)
    return xs, ys


def throughput(s, mode):
    """The throughput figure of a mode, in words, with what stopped it at the next rate up."""
    best = s["highest_rate"][mode]
    if not best:
        said = "none of the rates"
    elif s["highest_rate_is_the_highest_tried"][mode]:
        said = f"at least {best:,} assigns/s (the highest rate tried)"
    else:
        said = f"{best:,} assigns/s"
    if s["stopped_at"][mode]:
        rate, why = s["stopped_at"][mode]
        said += f"; at {rate:,}, {why}"
    return said


def throughput_caption(s):
    """What the assigns-per-second chart says its figure is, and the figure itself."""
    limit = s["latency_p99_limit_ms"]
    return (f"The throughput figure is the highest rate at which every run counts and every run's assign p99 is "
            f"under {limit:g} ms, a provisional limit the AI tool proposed (the outline sets none), at that rate and "
            f"every lower one: batching on, {throughput(s, 'on')}; batching off, {throughput(s, 'off')}. A hollow "
            "point is a rate at which a run's p99 was not shown to be under the limit (over it, or only a lower bound): "
            "drawn, but above the figure, as is every "
            "point after the first hollow one.")


def ms(m, key, digits=2):
    return ("≥ " if key in m["lower_bounds"] else "") + f"{m[key]:.{digits}f}"


def markdown(s):
    lines = ["# Phase 1 measurements: summary", "",
             "Written by bench/summarize_phase1.py from the result files beside it. Medians of three runs. "
             "Assign latency is the generator's, over the 60 s window; commit and snapshot times are the leader's "
             "own histograms (bucket estimates), from the end of the warm-up until the generator's last read, after "
             "its drain. \"≥\" marks a lower bound: an assign quantile of a run with censored assigns (recorded with "
             "the time they had waited when the run gave up on them) or one that reads the generator's histogram top "
             f"({HIST_TOP_MS / 1000:g} s), and a commit or snapshot quantile past the histogram's last bucket.", "",
             "Snapshots taken per run of a reported setting: " + (f"{s['snapshot_counts'][0]:g} to {s['snapshot_counts'][1]:g}"
                                                                  if s["snapshot_counts"] else "none reported")
             + (f". A run took no snapshot (or reported no snapshot histogram), so gave no snapshot time, in: "
                f"{', '.join(s['no_snapshot'])}" if s["no_snapshot"] else "")
             + ". With few snapshots in a run, its snapshot p99 is in effect the slowest one's bucket.", "",
             f"Commit: {', '.join(s['commits']) or 'none counted'}", "",
             "Evidence folder: " + EVIDENCE_FOLDERS.get(s.get("evidence_folder", ""), "not recorded") + "", "",
             f"Go: {s.get('go_setup') or 'not recorded'}", "",
             f"Limits: {s['limits']}", "",
             f"Where they ran: {s['machine'] or 'not recorded'}", "",
             f"Latency limit (provisional; the outline sets none): in every run, the generator's assign p99 under "
             f"{s['latency_p99_limit_ms']} ms. The throughput figure and the target keep to it. The table gives every "
             "setting that counted, under the limit or not (a p99 that is only a lower bound counts as under it only if "
             "the run gives an upper bound under it: its p99.9, when at most "
             f"{CENSORED_SHARE_FOR_A_P99_BOUND:.1%} of its measured assigns are censored); the problems below give the "
             "latency of each run that did not count and has a readable result, marked as not counted (and, if the "
             "runs come from more than one commit or machine set-up, with the one it was measured on), and the list "
             "after them the latency of each counted run of a setting not reported (or, if the runs come from more "
             "than one commit or machine set-up, why it does not list them): together they are the whole "
             "latency-versus-rate curve.", "",
             f"| Setting | OK assigns/s | assign p50 / p99 / p99.9 (ms) | every run's assign p99 under {s['latency_p99_limit_ms']} ms | commit p50 / p99 (ms) | snapshots, p50 / p99 (ms) |",
             "|---|---|---|---|---|---|"]
    for name, v in s["settings"].items():
        if not v["reported"]:
            lines.append(f"| {name} | not reported: {v['why']} | | | | |")
            continue
        m = v["median"]
        snap = f"{m['snapshots']:.0f}, {ms(m, 'snapshot_p50_ms', 1)} / {ms(m, 'snapshot_p99_ms', 1)}" if "snapshot_p50_ms" in m else f"{m['snapshots']:.0f}"
        under = "no" if any(over_latency_limit(r) for r in v["runs"]) else "yes"
        lines.append(f"| {name} | {m['ok_assigns_per_sec']:.1f} | {ms(m, 'assign_p50_ms')} / {ms(m, 'assign_p99_ms')} / {ms(m, 'assign_p99_9_ms')}"
                     f" | {under} | {ms(m, 'commit_p50_ms')} / {ms(m, 'commit_p99_ms')} | {snap} |")
    for mode in ("on", "off"):
        lines += ["", f"Highest rate at which every run counts and has its assign p99 under {s['latency_p99_limit_ms']} ms, batching {mode}: {throughput(s, mode)}"]
    lines += ["", f"Target ({TARGET_RATE} assigns/s, batching on, every run at least {TARGET_SHARE:.0%} of it answered OK "
              f"and its assign p99 under {s['latency_p99_limit_ms']} ms): "
              + {True: "met", False: "not met", None: "not reported"}[s["target"]]
              + (f": {s['target_why']}" if s.get("target_why") else ""), ""]
    if s["problems"]:
        lines += ["Problems (runs that did not count, and why settings are not reported):", ""] + [f"- {p}" for p in s["problems"]] + [""]
    kept = [f"- {name} run {r['run']}: assign p50 / p99 {ms(r, 'assign_p50_ms')} / {ms(r, 'assign_p99_ms')} ms, "
            "counted; the setting is not reported" for name, v in s["settings"].items() if not v["reported"]
            for r in v.get("counted_runs", [])]
    if s.get("mixed") and any(v.get("counted_runs_left_out") for v in s["settings"].values()):
        lines += ["Counted runs of settings not reported: not listed, because the runs come from more than one commit "
                  "or machine set-up (see the problems), so their numbers can't be read together.", ""]
    elif kept:
        lines += ["Counted runs of settings not reported (their latency, so that the latency-versus-rate curve is whole):", ""] + kept + [""]
    return "\n".join(lines)


EVIDENCE_FOLDERS = {
    "default": "the default one (from WSL, the Windows user's local application data).",
    "PHASE1_EVIDENCE": "one set by PHASE1_EVIDENCE, for the script's tests: these runs are not a measurement.",
}

FOLDERS = {
    "default": "These are the attempts recorded in the default evidence folder (from WSL, the "
               "Windows user's local application data).",
    "PHASE1_EVIDENCE": "These are the attempts recorded in a folder set by PHASE1_EVIDENCE, for the "
                       "script's tests, whose runs are not a measurement: attempts recorded in any "
                       "other folder are not listed.",
}


def attempts(root, reported="", folder=""):
    """Every whole call's attempt under <root> (one folder per commit, as bench/phase1.sh
    keeps them), in the order they started, with how many of its runs count and the
    target's verdict, as Markdown; the one named <reported> is marked, and <folder>
    (default or PHASE1_EVIDENCE) says which evidence folder <root> is in: attempts
    recorded in another are not listed."""
    total = RUNS * len(settings())
    lines = ["# Every attempt at the Phase 1 measurements", "",
             "One line per commit a whole call ran at, in the order the attempts started; "
             "the measurements reported are the ones in this folder, marked. "
             + FOLDERS.get(folder, "Which evidence folder they were recorded in is not known: attempts "
                                   "recorded in any other are not listed."), "",
             "| Commit | Started (UTC) | Runs that count | Target |", "|---|---|---|---|"]
    rows = []
    for name in os.listdir(root):
        d = os.path.join(root, name)
        if not os.path.isdir(d):
            continue
        s = summarize(d)
        if s["mixed"]:
            counted = "not counted: runs from more than one commit or machine set-up"
        else:
            n = sum(len(v["runs"]) if v["reported"] else len(v.get("counted_runs", [])) for v in s["settings"].values())
            counted = f"{n} of {total}"
        try:
            with open(os.path.join(d, "attempt-started"), encoding="utf-8") as f:
                started = f.read().strip()
        except OSError:
            started = ""  # none recorded: sorted first, as "unknown"
        mark = " (reported here)" if name == reported else ""
        verdict = {True: "met", False: "not met", None: "not reported"}[s["target"]]
        rows.append((started, name, f"| {name}{mark} | {started or 'unknown'} | {counted} | {verdict} |"))
    lines += [r for *_, r in sorted(rows)]
    return "\n".join(lines) + "\n"


def main(argv):
    if argv[1:2] == ["--settings"]:
        for name, (server, loadgen) in settings().items():
            print(name, " ".join(server), "|", " ".join(loadgen))
        return 0
    if argv[1:2] == ["--placement"]:
        print(" ".join(REPLICA_CPUS))
        print(LOADGEN_CPUS)
        return 0
    if argv[1:2] == ["--attempts"]:
        if len(argv) not in (3, 4, 5):
            print("summarize_phase1.py: --attempts <root> [<reported> [<folder>]]", file=sys.stderr)
            return 2
        sys.stdout.write(attempts(*argv[2:]))
        return 0
    if argv[1:2] == ["--check"]:
        path, setting = argv[2], argv[3]
        run = int(os.path.basename(path).removeprefix("run").removesuffix(".json"))
        try:
            with open(path, encoding="utf-8") as f:
                problem = run_problem(json.load(f), setting, run, read_status(path)) or memory_problem(path)
        except FileNotFoundError:
            problem = f"no result ({read_status(path) or 'no exit status recorded'})"
        except (OSError, ValueError, KeyError, TypeError, AttributeError) as e:
            problem = f"unreadable result: {type(e).__name__}"
        if problem:
            print(f"{path}: {problem}", file=sys.stderr)
            return 1
        return 0
    results = argv[1] if len(argv) > 1 else os.path.join(os.path.dirname(os.path.abspath(__file__)), "results", "phase1")
    s = summarize(results)
    with open(os.path.join(results, "summary.json"), "w", encoding="utf-8", newline="\n") as f:
        json.dump(s, f, indent=1, ensure_ascii=False)
        f.write("\n")
    with open(os.path.join(results, "summary.md"), "w", encoding="utf-8", newline="\n") as f:
        f.write(markdown(s))
    print(markdown(s))
    return 0 if not s["problems"] else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv))
