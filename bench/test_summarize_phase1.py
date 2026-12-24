"""Tests of the rules in summarize_phase1.py, on made-up result files.

    python -m unittest discover -s bench -p "test_*.py"

Each test builds results with only the fields summarize_phase1.py reads, and checks the
verdict the rules give: each check has a result it must refuse.
"""

import copy
import json
import os
import tempfile
import unittest

import summarize_phase1 as p1

COMMIT = "0123456789abcdef0123456789abcdef01234567"


def run(setting="batch-on-500", run_no=1, ok_per_sec=None, commit_p99=4.0):
    """One result file's worth of fields for a run of a setting that passes every check."""
    server, loadgen = p1.settings()[setting]
    rate = float(loadgen[loadgen.index("-rate") + 1])
    ok = rate if ok_per_sec is None else ok_per_sec
    return {
        "config": {"assign_rate_per_sec": rate, "duration": "1m10s", "warmup": "10s", "vehicles": 2000,
                   "max_in_flight": 256, "arrivals": "even", "seed": run_no,
                   "note": "replicas on CPUs 0-1 2-3 4-5"},
        "valid": True,
        "invalid_because": [],
        "git_commit": COMMIT,
        "server": {
            "info": {"server": "assignd", "git_commit": COMMIT, "faults": "none (built without faultinject)",
                     "batch": server[0].split("=")[1], "tick": "100ms", "election_ticks": "10",
                     "expire_every": "1s", "snapshot_every": "0", "keep_entries": "0"},
            "histograms": {
                p1.COMMIT: {"count": rate * 60, "p50": {"estimate_ms": commit_p99 / 4}, "p99": {"estimate_ms": commit_p99}},
                p1.SNAPSHOT: {"count": 2, "p50": {"estimate_ms": 30.0}, "p99": {"estimate_ms": 60.0}},
            },
        },
        # 10 s of warm-up at half the rate (left out), then the 60 s window.
        "assign": {"ok_replies_per_second": [int(rate / 2)] * 10 + [int(ok)] * 60,
                   "latency_from_scheduled": {"p50_ms": 2.0, "p99_ms": 6.0, "p99_9_ms": 9.0}},
    }


class RunChecks(unittest.TestCase):
    def test_a_good_run_counts(self):
        for setting in p1.settings():
            self.assertIsNone(p1.run_problem(run(setting), setting, 1), setting)

    def bad(self, d, want, setting="batch-on-500", run_no=1):
        problem = p1.run_problem(d, setting, run_no)
        self.assertIsNotNone(problem, f"a run that should not count did: want {want!r}")
        self.assertIn(want, problem)

    def test_an_invalid_run_does_not_count(self):
        d = run()
        d["valid"], d["invalid_because"] = False, ["there was an election"]
        self.bad(d, "the run is invalid")

    def test_a_dirty_or_mixed_build_does_not_count(self):
        d = run()
        d["git_commit"] = "unknown"
        self.bad(d, "not a clean commit")
        d = run()
        d["server"]["info"]["git_commit"] = "f" * 40
        self.bad(d, "is not the generator's")

    def test_a_fault_injection_build_does_not_count(self):
        d = run()
        d["server"]["info"]["faults"] = "faultinject build; failing syncs off"
        self.bad(d, "fault injection")

    def test_the_other_batching_mode_does_not_count(self):
        self.bad(run("batch-off-500"), "the server's batch is 'false', not 'true'")
        self.bad(run("batch-on-500"), "the server's batch is 'true', not 'false'", setting="batch-off-500")

    def test_a_replica_not_at_the_production_settings_does_not_count(self):
        for k, v in {"election_ticks": "50", "tick": "20ms", "snapshot_every": "100", "keep_entries": "7", "expire_every": "200ms"}.items():
            d = run()
            d["server"]["info"][k] = v
            self.bad(d, f"the server's {k} is {v!r}")

    def test_another_rate_seed_or_length_does_not_count(self):
        self.bad(run("batch-on-1000"), "assign_rate_per_sec is 1000.0, not '500'")
        self.bad(run(run_no=2), "seed is 2, not '1'")
        d = run()
        d["config"]["duration"] = "30s"
        self.bad(d, "duration is '30s', not '70s'")

    def test_no_commit_times_does_not_count(self):
        d = run()
        del d["server"]["histograms"][p1.COMMIT]
        self.bad(d, "no commit times")


class Summary(unittest.TestCase):
    def write(self, folder, runs):
        for (setting, n), d in runs.items():
            os.makedirs(os.path.join(folder, setting), exist_ok=True)
            with open(os.path.join(folder, setting, f"run{n}.json"), "w", encoding="utf-8") as f:
                json.dump(d, f)

    def all_runs(self, **kw):
        return {(s, n): run(s, n, **kw) for s in p1.settings() for n in range(1, p1.RUNS + 1)}

    def test_medians_window_and_target(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            runs[("batch-on-500", 2)] = run("batch-on-500", 2, commit_p99=8.0)
            runs[("batch-on-500", 3)] = run("batch-on-500", 3, commit_p99=1.0)
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertEqual(s["problems"], [])
        m = s["settings"]["batch-on-500"]["median"]
        self.assertEqual(m["commit_p99_ms"], 4.0)
        # The warm-up's seconds, at half the rate, are left out of the window.
        self.assertEqual(m["ok_assigns_per_sec"], 500)
        self.assertEqual(m["snapshots"], 2)
        self.assertIs(s["target"], True)
        self.assertEqual(s["machine"], "replicas on CPUs 0-1 2-3 4-5")

    def test_a_run_short_of_the_target_fails_it(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            runs[("batch-on-500", 3)] = run("batch-on-500", 3, ok_per_sec=490)
            self.write(tmp, runs)
            self.assertIs(p1.summarize(tmp)["target"], False)

    def test_a_setting_with_a_run_that_does_not_count_is_not_reported(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            bad = copy.deepcopy(runs[("batch-off-250", 2)])
            bad["valid"] = False
            runs[("batch-off-250", 2)] = bad
            del runs[("batch-on-2000", 3)]
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertFalse(s["settings"]["batch-off-250"]["reported"])
        self.assertFalse(s["settings"]["batch-on-2000"]["reported"])
        self.assertTrue(s["settings"]["batch-on-250"]["reported"])
        self.assertEqual(len(s["problems"]), 2)
        self.assertIn("batch-on-2000 run 3: no result", s["problems"])

    def test_the_target_is_not_reported_without_its_setting(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            del runs[("batch-on-500", 1)]
            self.write(tmp, runs)
            self.assertIsNone(p1.summarize(tmp)["target"])


if __name__ == "__main__":
    unittest.main()
