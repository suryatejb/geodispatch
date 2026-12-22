"""Tests of the rules in summarize.py, on made-up result files.

    python -m unittest discover -s bench -p "test_*.py"

Each test writes result files with only the fields summarize.py reads, into a temporary
folder, and checks the verdict the rules give.
"""

import contextlib
import copy
import io
import json
import os
import tempfile
import unittest

import summarize

COMMIT = "0123456789abcdef0123456789abcdef01234567"


def run(update_p99=0.4, query_p99=0.11, valid=True, share=1.0, bound_hits=0, update_calls=6000,
        commit=COMMIT, server_commit=None, faults=summarize.NO_FAULTS):
    """One result file's worth of fields, at the headline setting."""
    def stream(p99, calls):
        return {
            "server_side": {"count": calls, "p50": {"estimate_ms": p99 / 3},
                            "p99": {"estimate_ms": p99}, "p99_9": {"estimate_ms": p99 * 2}},
            "latency_from_scheduled": {"count": calls, "p50_ms": p99 / 2, "p99_ms": p99 + 1,
                                       "p99_9_ms": p99 + 2},
            "rates": {"achieved_per_sec": 100 * share, "achieved_share": share},
            "generator_lag": {"p99_ms": 1.0},
            "in_flight_bound_hits": bound_hits,
        }
    return {
        "config": {"duration": "1m10s", "warmup": "10s", "batch_size": 100, "arrivals": "even",
                   "update_rate_per_sec": 10000, "query_rate_per_sec": 2000, "k": 10, "seed": 1,
                   "vehicles": 10000, "max_in_flight_per_stream": 256},
        "valid": valid,
        "invalid_because": [] if valid else ["planted"],
        "git_commit": commit,
        "cpu_affinity": "4-7",
        "server": {"info": {"cpus": "0-1", "resolution": "9", "mutex_profile_rate": "1",
                            "git_commit": commit if server_commit is None else server_commit,
                            "faults": faults},
                   "updates": {"applied": 600000}},
        "streams": {summarize.UPD: stream(update_p99, update_calls),
                    summarize.QRY: stream(query_p99, 120000)},
    }


# The six settings the overhead check and the lock rule read, with numbers that pass.
CLEAN = {
    "lock-2cpu-queries": [run(), run(), run()],
    "overhead-2cpu-queries-noprof": [run(update_p99=0.39), run(update_p99=0.39), run(update_p99=0.39)],
    "lock-2cpu-noqueries": [run(update_p99=0.3), run(update_p99=0.3), run(update_p99=0.3)],
    "lock-4cpu-queries": [run(), run(), run()],
    "overhead-4cpu-queries-noprof": [run(update_p99=0.39)],
    "lock-4cpu-noqueries": [run(update_p99=0.3), run(update_p99=0.3), run(update_p99=0.3)],
}


class Rules(unittest.TestCase):
    def summarise(self, settings, failed=None):
        """Write the settings' runs, summarise them, and return (exit status, summary.json).
        failed names, per setting, run numbers that left no result."""
        with tempfile.TemporaryDirectory() as d:
            for name, runs in settings.items():
                os.makedirs(os.path.join(d, name))
                for i, r in enumerate(runs, 1):
                    with open(os.path.join(d, name, f"run{i}.json"), "w", encoding="utf-8") as f:
                        json.dump(r, f)
                for i in (failed or {}).get(name, []):
                    with open(os.path.join(d, name, f"run{i}.json.failed"), "w", encoding="utf-8") as f:
                        f.write(COMMIT + "\nno result\n")
            old = summarize.RESULTS
            summarize.RESULTS = d
            err = io.StringIO()
            try:
                with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(err):
                    status = summarize.main()
            finally:
                summarize.RESULTS = old
            self.stderr = err.getvalue()
            path = os.path.join(d, "summary.json")
            report, self.markdown = None, None
            if os.path.exists(path):
                with open(path, encoding="utf-8") as f:
                    report = json.load(f)
                with open(os.path.join(d, "summary.md"), encoding="utf-8") as f:
                    self.markdown = f.read()
            return status, report

    def with_runs(self, **changes):
        settings = copy.deepcopy(CLEAN)
        for name, runs in changes.items():
            settings[name.replace("_", "-")] = runs
        return settings

    def verdicts(self, settings):
        status, report = self.summarise(settings)
        self.assertFalse(status, self.stderr)
        return ({o["cpus"]: o["verdict"] for o in report["overhead"]},
                {r["cpus"]: r["verdict"] for r in report["lock_rule"]})

    def test_clean_runs(self):
        overhead, lock = self.verdicts(CLEAN)
        self.assertEqual(overhead, {"2": "small", "4": "small"})
        self.assertEqual(lock, {"2": "does not trigger", "4": "does not trigger"})

    def test_overhead_not_small(self):
        # 0.4 against 0.25 ms: 0.15 ms apart, above both 10% and 0.1 ms.
        slow = [run(update_p99=0.25)] * 3
        overhead, _ = self.verdicts(self.with_runs(overhead_2cpu_queries_noprof=slow))
        self.assertEqual(overhead["2"], "not small")

    def test_overhead_floor(self):
        # 0.4 against 0.32 ms: 20% apart, but under 0.1 ms, so small.
        overhead, _ = self.verdicts(self.with_runs(overhead_2cpu_queries_noprof=[run(update_p99=0.32)] * 3))
        self.assertEqual(overhead["2"], "small")

    def test_overhead_share(self):
        # 6.0 against 5.0 ms: 1 ms apart is over 0.1 ms and over 10% of 5 ms.
        overhead, _ = self.verdicts(self.with_runs(lock_2cpu_queries=[run(update_p99=6.0)] * 3,
                                                   overhead_2cpu_queries_noprof=[run(update_p99=5.0)] * 3))
        self.assertEqual(overhead["2"], "not small")

    def test_overhead_on_four_cpus_needs_valid_runs(self):
        # The one run without the profile is valid, and so are runs 2 and 3 with it, but run
        # 1 with it, the one it is compared with, is not.
        overhead, _ = self.verdicts(self.with_runs(
            lock_4cpu_queries=[run(valid=False, update_p99=9.0), run(), run()]))
        self.assertEqual(overhead["4"], "incomplete: run 1 is missing or invalid on a side")

    def test_overhead_on_four_cpus_compares_run_1(self):
        # Runs 2 and 3 with the profile are slow, run 1 is not: run 1 against run 1 is small,
        # where the medians would not be.
        overhead, _ = self.verdicts(self.with_runs(
            lock_4cpu_queries=[run(), run(update_p99=9.0), run(update_p99=9.0)]))
        self.assertEqual(overhead["4"], "small")

    def test_overhead_on_four_cpus_not_small(self):
        overhead, _ = self.verdicts(self.with_runs(lock_4cpu_queries=[run(update_p99=2.0), run(), run()]))
        self.assertEqual(overhead["4"], "not small")

    def test_overhead_share_decides(self):
        # 5.4 against 5.0 ms: 0.4 ms is above the 0.1 ms floor but under 10% of 5 ms.
        overhead, _ = self.verdicts(self.with_runs(lock_2cpu_queries=[run(update_p99=5.4)] * 3,
                                                   overhead_2cpu_queries_noprof=[run(update_p99=5.0)] * 3))
        self.assertEqual(overhead["2"], "small")

    def test_overhead_reads_the_queries(self):
        # Updates alike; queries 0.4 against 0.2 ms.
        overhead, _ = self.verdicts(self.with_runs(
            overhead_2cpu_queries_noprof=[run(update_p99=0.4, query_p99=0.2)] * 3,
            lock_2cpu_queries=[run(update_p99=0.4, query_p99=0.4)] * 3))
        self.assertEqual(overhead["2"], "not small")

    def test_overhead_needs_three_valid_runs(self):
        overhead, _ = self.verdicts(self.with_runs(
            overhead_2cpu_queries_noprof=[run(update_p99=0.39), run(update_p99=0.39), run(valid=False)]))
        self.assertEqual(overhead["2"], "incomplete: fewer than three valid runs on a side")

    def test_condition_2_triggers(self):
        # 6 ms with queries against 1 ms without: over 3 times and over 5 ms.
        _, lock = self.verdicts(self.with_runs(lock_2cpu_queries=[run(update_p99=6.0)] * 3,
                                               lock_2cpu_noqueries=[run(update_p99=1.0)] * 3))
        self.assertEqual(lock["2"], "triggers (condition 2: updates much slower)")
        self.assertEqual(lock["4"], "does not trigger")

    def test_condition_2_needs_the_floor(self):
        # 4 ms against 1 ms: 4 times, but under 5 ms.
        _, lock = self.verdicts(self.with_runs(lock_4cpu_queries=[run(update_p99=4.0)] * 3,
                                               lock_4cpu_noqueries=[run(update_p99=1.0)] * 3))
        self.assertEqual(lock["4"], "does not trigger")

    def test_condition_2_needs_the_ratio(self):
        # 12 ms against 5 ms: over 5 ms, but under 3 times.
        _, lock = self.verdicts(self.with_runs(lock_4cpu_queries=[run(update_p99=12.0)] * 3,
                                               lock_4cpu_noqueries=[run(update_p99=5.0)] * 3))
        self.assertEqual(lock["4"], "does not trigger")

    def test_condition_2_uses_the_median(self):
        # One slow run of three does not move the median.
        _, lock = self.verdicts(self.with_runs(
            lock_2cpu_queries=[run(update_p99=50.0), run(), run()]))
        self.assertEqual(lock["2"], "does not trigger")

    def test_condition_1_triggers_on_invalid_runs(self):
        # With queries, only 95% of the updates are sent (so the runs are invalid); without
        # them, all are.
        behind = [run(valid=False, share=0.95)] * 3
        _, lock = self.verdicts(self.with_runs(lock_2cpu_queries=behind))
        self.assertEqual(lock["2"], "triggers (condition 1: updates don't keep up)")

    def test_condition_1_needs_the_other_side_to_keep_up(self):
        behind = [run(valid=False, share=0.95)] * 3
        _, lock = self.verdicts(self.with_runs(lock_2cpu_queries=behind, lock_2cpu_noqueries=behind))
        self.assertEqual(lock["2"], "inconclusive: fewer than three valid runs on a side")

    def test_condition_1_uses_the_median(self):
        # One run of three behind: the median run kept up.
        _, lock = self.verdicts(self.with_runs(lock_2cpu_queries=[run(valid=False, share=0.95), run(), run()]))
        self.assertEqual(lock["2"], "inconclusive: fewer than three valid runs on a side")

    def test_condition_1_boundary(self):
        # Exactly 99% sent keeps up.
        _, lock = self.verdicts(self.with_runs(lock_2cpu_queries=[run(share=0.99)] * 3))
        self.assertEqual(lock["2"], "does not trigger")

    def test_held_back_updates_outrank_condition_1(self):
        behind = [run(valid=False, share=0.95, bound_hits=10)] * 3
        _, lock = self.verdicts(self.with_runs(lock_2cpu_queries=behind))
        self.assertEqual(lock["2"], "inconclusive: updates were held back by the in-flight limit")

    def test_condition_2_boundaries(self):
        # Exactly 3 times (15 against 5 ms), and exactly 5 ms (5 against 1 ms): neither is above.
        _, lock = self.verdicts(self.with_runs(lock_2cpu_queries=[run(update_p99=15.0)] * 3,
                                               lock_2cpu_noqueries=[run(update_p99=5.0)] * 3,
                                               lock_4cpu_queries=[run(update_p99=5.0)] * 3,
                                               lock_4cpu_noqueries=[run(update_p99=1.0)] * 3))
        self.assertEqual(lock, {"2": "does not trigger", "4": "does not trigger"})

    def test_held_back_updates_are_inconclusive(self):
        _, lock = self.verdicts(self.with_runs(lock_2cpu_queries=[run(bound_hits=3), run(), run()]))
        self.assertEqual(lock["2"], "inconclusive: updates were held back by the in-flight limit")

    def test_too_few_update_calls_are_inconclusive(self):
        _, lock = self.verdicts(self.with_runs(lock_2cpu_noqueries=[run(update_calls=4999), run(), run()]))
        self.assertEqual(lock["2"], "inconclusive: a run had fewer than 5000 update calls")

    def test_too_few_valid_runs_are_inconclusive(self):
        _, lock = self.verdicts(self.with_runs(lock_4cpu_noqueries=[run(valid=False), run(), run()]))
        self.assertEqual(lock["4"], "inconclusive: fewer than three valid runs on a side")

    def test_missing_runs_are_inconclusive(self):
        _, lock = self.verdicts(self.with_runs(lock_4cpu_queries=[run(), run()]))
        self.assertEqual(lock["4"], "inconclusive: fewer than three runs on a side")

    def test_refuses_a_dirty_build(self):
        dirty = [run(server_commit=COMMIT + " (with uncommitted changes)"), run(), run()]
        status, report = self.summarise(self.with_runs(lock_2cpu_queries=dirty))
        self.assertEqual(status, 1)
        self.assertIsNone(report)
        self.assertIn("is not the generator's", self.stderr)

    def test_refuses_an_unknown_commit(self):
        status, _ = self.summarise(self.with_runs(k10=[run(commit="unknown")]))
        self.assertEqual(status, 1)
        self.assertIn("not a clean commit", self.stderr)

    def test_refuses_fault_injection(self):
        status, _ = self.summarise(self.with_runs(k10=[run(faults="hold-read-lock")]))
        self.assertEqual(status, 1)
        self.assertIn("fault injection", self.stderr)


    def test_medians_use_only_valid_runs(self):
        # Two of three runs invalid and slow: over all runs the median would be theirs.
        slow = run(valid=False, update_p99=50.0, query_p99=50.0)
        status, report = self.summarise(self.with_runs(k10=[run(), slow, slow]))
        self.assertFalse(status, self.stderr)
        row = report["rows"]["k10"]
        self.assertEqual(row["update_server_p99"], 0.4)
        self.assertEqual(row["update_server_p99_range"], [0.4, 0.4])
        self.assertEqual((row["runs"], row["valid_runs"]), (3, 1))

    def test_failed_runs_count_as_invalid(self):
        status, report = self.summarise(self.with_runs(k10=[run(), run()]), failed={"k10": [3]})
        self.assertFalse(status, self.stderr)
        row = report["rows"]["k10"]
        self.assertEqual((row["runs"], row["valid_runs"], row["failed_runs"]), (3, 2, 1))

    def test_refuses_runs_of_one_setting_that_differ(self):
        other = run()
        other["config"]["k"] = 50
        status, _ = self.summarise(self.with_runs(k10=[run(), other]))
        self.assertEqual(status, 1)
        self.assertIn("k differs", self.stderr)

    def test_refuses_runs_whose_server_settings_differ(self):
        other = run()
        other["server"]["info"]["resolution"] = "10"
        status, _ = self.summarise(self.with_runs(k10=[run(), other]))
        self.assertEqual(status, 1)
        self.assertIn("the server's settings differ", self.stderr)

    def test_shares_are_rounded_down(self):
        self.assertEqual(summarize.share(0.98999), "98.99%")
        self.assertEqual(summarize.share(0.99), "99.00%")
        self.assertEqual(summarize.share(1.0), "100.00%")
        status, _ = self.summarise(self.with_runs(**{"updates-20000": [run(share=0.98999, valid=False)] * 3}))
        self.assertFalse(status, self.stderr)
        self.assertIn("98.99%, 98.99%, 98.99%", self.markdown)


class Durations(unittest.TestCase):
    def test_seconds(self):
        self.assertEqual(summarize.seconds("1m10s"), 70)
        self.assertAlmostEqual(summarize.seconds("1.5s"), 1.5)
        self.assertAlmostEqual(summarize.seconds("500ms"), 0.5)
        self.assertAlmostEqual(summarize.seconds("2h0m1s"), 7201)


if __name__ == "__main__":
    unittest.main()
