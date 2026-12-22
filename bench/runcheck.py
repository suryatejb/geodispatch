"""Checks that a baseline result can count, shared by baseline.sh and summarize.py.

    python3 bench/runcheck.py <result.json> <server cpus> "<indexd flags>" <loadgen flags...>

prints the clean commit the result was built from, and exits 0, if the result passes both
checks below; otherwise it prints why to stderr and exits 1. baseline.sh runs it after
every run, and before reusing a saved one.
"""

import json
import re
import sys

COMMIT = re.compile(r"[0-9a-f]{40}")
NO_FAULTS = "none (built without faultinject)"

# loadgen flag -> the field of the result's "config" that records it.
LOADGEN_FIELDS = {
    "-update-rate": "update_rate_per_sec", "-query-rate": "query_rate_per_sec", "-k": "k",
    "-seed": "seed", "-arrivals": "arrivals", "-duration": "duration", "-warmup": "warmup",
    "-vehicles": "vehicles", "-batch": "batch_size", "-max-in-flight": "max_in_flight_per_stream",
}
# indexd flag -> the field of the server's own description, and its value when not given.
SERVER_FIELDS = {"-resolution": ("resolution", "9"), "-mutex-profile-rate": ("mutex_profile_rate", "0")}
LOADGEN_DEFAULTS = {"-arrivals": "even"}


def seconds(go_duration):
    """Seconds in a Go duration string such as "1m10s" or "500ms"."""
    total, units = 0.0, {"h": 3600, "m": 60, "s": 1, "ms": 1e-3, "us": 1e-6, "µs": 1e-6, "ns": 1e-9}
    for number, unit in re.findall(r"([0-9.]+)(h|ms|us|µs|ns|m|s)", go_duration):
        total += float(number) * units[unit]
    return total


def provenance_problem(d):
    """Why a result was not built from one clean commit without fault injection, or None."""
    gen = d.get("git_commit", "")
    srv = d.get("server", {}).get("info", {})
    if not COMMIT.fullmatch(gen):
        return f"the generator's commit is {gen!r}, not a clean commit"
    if srv.get("git_commit") != gen:
        return f"the server's commit {srv.get('git_commit')!r} is not the generator's {gen!r}"
    if srv.get("faults") != NO_FAULTS:
        return f"the server was built with fault injection ({srv.get('faults')!r})"
    return None


def same(expected, recorded):
    """Compare a flag's value with what the result recorded, as numbers or durations if they are."""
    if isinstance(recorded, (int, float)) and not isinstance(recorded, bool):
        return float(expected) == float(recorded)
    if re.fullmatch(r"[0-9.]+(h|m|s|ms|us|µs|ns)([0-9.]+(h|m|s|ms|us|µs|ns))*", str(recorded)):
        return seconds(expected) == seconds(recorded)
    return str(expected) == str(recorded)


def pairs(flags):
    """-name value pairs, and the flags that take no value, from a list of words."""
    values, switches, i = {}, set(), 0
    while i < len(flags):
        if i + 1 < len(flags) and not flags[i + 1].startswith("-"):
            values[flags[i]] = flags[i + 1]
            i += 2
        else:
            switches.add(flags[i])
            i += 1
    return values, switches


def setting_problem(d, cpus, server_flags, loadgen_flags):
    """Why a result was not run with these settings, or None."""
    info, config = d["server"]["info"], d["config"]
    if info.get("cpus") != cpus:
        return f"the server ran on CPUs {info.get('cpus')!r}, not {cpus!r}"
    values, _ = pairs(server_flags)
    for flag, (field, default) in SERVER_FIELDS.items():
        if str(info.get(field)) != values.get(flag, default):
            return f"the server's {field} is {info.get(field)!r}, not {values.get(flag, default)!r}"
    values, switches = pairs(loadgen_flags)
    for flag, value in {**LOADGEN_DEFAULTS, **values}.items():
        if flag not in LOADGEN_FIELDS:
            return f"no check for loadgen flag {flag}"
        if not same(value, config.get(LOADGEN_FIELDS[flag])):
            return f"{LOADGEN_FIELDS[flag]} is {config.get(LOADGEN_FIELDS[flag])!r}, not {value!r}"
    if ("-mutex-profile" in switches) != bool(d.get("mutex_profile_file")):
        return "the mutex profile was saved where it should not be, or not saved where it should"
    return None


def main(argv):
    path, cpus, server_flags, loadgen_flags = argv[1], argv[2], argv[3].split(), argv[4:]
    try:
        with open(path, encoding="utf-8") as f:
            d = json.load(f)
        problem = provenance_problem(d) or setting_problem(d, cpus, server_flags, loadgen_flags)
    except (OSError, ValueError, KeyError, TypeError) as e:
        problem = f"unreadable result: {e!r}"
    if problem:
        print(f"{path}: {problem}", file=sys.stderr)
        return 1
    print(d["git_commit"])
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
