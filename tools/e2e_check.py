"""The checks of the end-to-end assign run (tools/e2e_assign.sh): that the run counts and
that every check assignload makes ran.

    python3 tools/e2e_check.py <result.json> <commit>

prints nothing and exits 0 if the result passes every check below; otherwise it prints
each problem to stderr and exits 1. <commit> is the commit the run must come from (the
checkout's HEAD).

assignload's own verdict ("valid") is not taken on trust: each check it makes is read
again from the part of the result that records it, so a check that did not run (its part
missing, or empty) fails here even if the verdict says the run was valid.
"""

import json
import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "bench"))
from runcheck import provenance_problem, same  # noqa: E402

# The run tools/e2e_assign.sh asks for: assignload flag -> the field of "config".
RUN = {"-duration": ("duration", "15s"), "-warmup": ("warmup", "5s"), "-rate": ("assign_rate_per_sec", "50"),
       "-vehicles": ("vehicles", "200"), "-max-in-flight": ("max_in_flight", "64"),
       "-arrivals": ("arrivals", "even"), "-seed": ("seed", "1")}
# The replicas' timing: the test clusters' (50 ticks of 40 ms), not production's, so that
# a stall of the CI runner can't end a leadership during the run (an election makes the
# run invalid).
SERVER = {"tick": "40ms", "election_ticks": "50"}
COMMIT_HISTOGRAM = "geodispatch_commit_duration_seconds"
LEADER, TERM = "geodispatch_raft_is_leader", "geodispatch_raft_term"
SHARE = 0.99


def number(x):
    """x if it is a number (not a bool, not null), else None."""
    return x if isinstance(x, (int, float)) and not isinstance(x, bool) else None


def positive(x):
    return number(x) is not None and x > 0


def obj(x):
    """x if it is an object (a dict), else an empty one: a part written as null, or as
    something other than an object, reads as missing, so its checks fail without an error."""
    return x if isinstance(x, dict) else {}


def problems(d, commit):
    """Every reason the result does not pass, in the order of the checks."""
    out = []

    def need(ok, why):
        if not ok:
            out.append(why)

    # provenance_problem reads the server's info as an object.
    p = provenance_problem(d) if obj(obj(d.get("server")).get("info")) else "the server's info is not recorded"
    need(p is None, p)
    need(d.get("git_commit") == commit, f"the run was built from {d.get('git_commit')!r}, not {commit!r}")
    # assignload's verdict.
    need(d.get("valid") is True, f"assignload says the run is invalid: {d.get('invalid_because')}")
    need(d.get("invalid_because") == [], f"assignload lists reasons the run is invalid: {d.get('invalid_because')}")
    # The run asked for, and the replicas' timing.
    config, info = obj(d.get("config")), obj(obj(d.get("server")).get("info"))
    for flag, (field, want) in RUN.items():
        need(field in config and same(want, config[field]), f"the run's {field} is {config.get(field)!r}, not {want!r} ({flag})")
    for field, want in SERVER.items():
        need(info.get(field) == want, f"the server's {field} is {info.get(field)!r}, not {want!r}")
    # Each of assignload's checks, from what it recorded.
    server = obj(d.get("server"))
    need(server.get("raft_checks") == "done", f"the election check's state is {server.get('raft_checks')!r}, not 'done'")
    gauges = obj(server.get("gauges"))
    need(gauges.get(LEADER) == {"start": 1, "end": 1}, f"the target did not lead at both ends of the window: {gauges.get(LEADER)}")
    term = obj(gauges.get(TERM))
    need(number(term.get("start")) is not None and term.get("start") == term.get("end"),
         f"the Raft term changed, or was not read, in the window: {term}")
    assign_times = obj(obj(server.get("call_times")).get("Assign"))
    need(positive(assign_times.get("count")), f"the server reported no Assign times: {assign_times or 'none'}")
    a = obj(d.get("assign"))
    # assignload checks only that the server counted some Assign times; read again, the
    # server's count in the window must also be about the assigns assignload measured
    # in it (the same window, scraped at its ends), and their mean above 0.
    measured = obj(a.get("latency_from_scheduled")).get("count")
    if positive(assign_times.get("count")) and positive(measured):
        need(assign_times["count"] >= SHARE * measured,
             f"the server counted {assign_times['count']} Assign times, under {SHARE:.0%} of the {measured} assigns measured")
        need(positive(assign_times.get("mean_ms")), f"the server's Assign times have a mean of {assign_times.get('mean_ms')!r} ms, not above 0")
    need(positive(obj(obj(server.get("histograms")).get(COMMIT_HISTOGRAM)).get("count")), "the server reported no commit times")
    rates = obj(a.get("rates"))
    need(rates.get("valid") is True and number(rates.get("achieved_share")) is not None and rates["achieved_share"] >= SHARE,
         f"the generator sent under {SHARE:.0%} of what it scheduled: {rates or 'not recorded'}")
    need(positive(measured), "no assign was measured")
    need(a.get("errors", None) == {}, f"assigns answered with an error: {a.get('errors', 'not recorded')}")
    for field in ("censored", "unfinished", "unsent_at_end"):
        need(a.get(field, None) == 0, f"the assigns' {field} is {a.get(field, 'not recorded')}, not 0")
    r = obj(d.get("rides"))
    need(positive(r.get("assigns_sent")) and r.get("completed") == r.get("assigns_sent"),
         f"rides completed {r.get('completed')!r} of {r.get('assigns_sent')!r} assigns sent")
    need(r.get("assigns_not_sent_no_free_vehicle", None) == 0,
         f"assigns found no free vehicle: {r.get('assigns_not_sent_no_free_vehicle', 'not recorded')}")
    need(r.get("failures", None) == {}, f"rides failed: {r.get('failures', 'not recorded')}")
    need(positive(r.get("vehicles")) and r.get("vehicles_free_at_end") == r.get("vehicles"),
         f"vehicles free at the end: {r.get('vehicles_free_at_end')!r} of {r.get('vehicles')!r}")
    return out


def main(argv):
    if len(argv) != 3:
        print("usage: e2e_check.py <result.json> <commit>", file=sys.stderr)
        return 2
    try:
        with open(argv[1], encoding="utf-8") as f:
            d = json.load(f)
    except (OSError, ValueError) as e:
        print(f"e2e_check.py: no readable result: {type(e).__name__}", file=sys.stderr)
        return 1
    if not isinstance(d, dict):
        print("e2e_check.py: the result is not an object", file=sys.stderr)
        return 1
    found = problems(d, argv[2])
    for p in found:
        print(f"e2e_check.py: {p}", file=sys.stderr)
    return 1 if found else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
