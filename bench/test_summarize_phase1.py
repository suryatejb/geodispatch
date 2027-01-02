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
        "config": {"assign_rate_per_sec": rate, "duration": "1m10s", "warmup": "10s", "vehicles": 8000,
                   "max_in_flight": 4096, "arrivals": "even", "seed": run_no,
                   "note": f"replicas on CPUs 0-1 2-3 4-5; replica data directories on ext4 (findmnt); 16 CPUs; "
                           f"leader: replica {run_no}; extra assignd flags: '{server[0]}'"},
        "valid": True,
        "invalid_because": [],
        "git_commit": COMMIT,
        "cpu_affinity": "6-9",
        "server": {
            "info": {"server": "assignd", "git_commit": COMMIT, "faults": "none (built without faultinject)",
                     "batch": server[0].split("=")[1], "tick": "100ms", "election_ticks": "10",
                     "expire_every": "1s", "snapshot_every": "0", "keep_entries": "0",
                     "cpus": "2-3", "gomaxprocs": "2"},
            "gauges": {p1.LEADER: {"start": 1, "end": 1}},
            "histograms": {
                p1.COMMIT: {"count": rate * 60, "p50": {"estimate_ms": commit_p99 / 4}, "p99": {"estimate_ms": commit_p99}},
                p1.SNAPSHOT: {"count": 2, "p50": {"estimate_ms": 30.0}, "p99": {"estimate_ms": 60.0}},
            },
        },
        # The 60 s window's assigns, all answered OK unless ok_per_sec says fewer: the rest
        # answered with an error. By arrival, the warm-up's seconds come first and the
        # drain's replies land in the last second, as assignload counts them; neither is used.
        "assign": {"ok_replies_per_second": [int(rate / 2)] * 10 + [int(ok)] * 59 + [int(ok) * 3],
                   "latency_from_scheduled": {"count": int(rate * 60), "p50_ms": 2.0, "p99_ms": 6.0, "p99_9_ms": 9.0},
                   "errors": {"Unavailable": int((rate - ok) * 60)} if ok < rate else {}, "censored": 0,
                   "values_beyond_histogram": 0},
    }


class RunChecks(unittest.TestCase):
    def test_a_good_run_counts(self):
        for setting in p1.settings():
            self.assertIsNone(p1.run_problem(run(setting), setting, 1, "exit 0"), setting)

    def bad(self, d, want, setting="batch-on-500", run_no=1, status="exit 0"):
        problem = p1.run_problem(d, setting, run_no, status)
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
        d["server"]["histograms"][p1.COMMIT]["count"] = 0
        self.bad(d, "no commit times")

    def test_a_run_whose_script_did_not_end_cleanly_does_not_count(self):
        self.bad(run(), "did not end cleanly: exit 1", status="exit 1")
        self.bad(run(), "did not end cleanly: started; did not finish", status="started; did not finish")
        self.bad(run(), "did not end cleanly: no exit status recorded", status=None)
        # A clean exit that a check after the run refused: the reason, with no claim that
        # the script did not end cleanly.
        self.bad(run(), "the run does not count: the Go set-up changed during the run",
                 status="exit 0; the Go set-up changed during the run")
        self.bad(run(), "did not end cleanly: exit 0;", status="exit 0;")

    def test_another_placement_does_not_count(self):
        d = run()
        d["server"]["info"]["cpus"] = "8-9"
        self.bad(d, "the leader ran on CPUs '8-9'")
        d = run()
        d["server"]["info"]["gomaxprocs"] = "16"
        self.bad(d, "with GOMAXPROCS '16'")
        d = run()
        d["cpu_affinity"] = "14-15"
        self.bad(d, "the generator ran on CPUs '14-15', not '6-9'")

    def test_data_not_on_an_ext4_disk_does_not_count(self):
        for fs in ("tmpfs", "9p", "overlay", "ext3"):
            d = run()
            d["config"]["note"] = d["config"]["note"].replace("ext4", fs)
            self.bad(d, f"data directories were not on ext4: {fs}")
        d = run()
        d["config"]["note"] = "replicas on CPUs 0-1 2-3 4-5"
        self.bad(d, "data directories were not on ext4: not recorded")

    def test_another_server_does_not_count(self):
        d = run()
        d["server"]["info"]["server"] = "indexd"
        self.bad(d, "the server's server is 'indexd', not 'assignd'")

    def test_a_target_that_did_not_lead_throughout_does_not_count(self):
        for gauge in ({"start": 0, "end": 0}, {"start": 1, "end": 0}, None):
            d = run()
            if gauge is None:
                del d["server"]["gauges"]
            else:
                d["server"]["gauges"][p1.LEADER] = gauge
            self.bad(d, "did not lead through the window")

    def test_a_result_missing_a_field_the_summary_reads_does_not_count(self):
        d = run()
        del d["assign"]["latency_from_scheduled"]["p99_9_ms"]
        with self.assertRaises(KeyError):
            p1.run_problem(d, "batch-on-500", 1, "exit 0")


class Summary(unittest.TestCase):
    maxDiff = None

    def write(self, folder, runs, statuses=None, memories=None):
        for (setting, n), d in runs.items():
            os.makedirs(os.path.join(folder, setting), exist_ok=True)
            with open(os.path.join(folder, setting, f"run{n}.json"), "w", encoding="utf-8") as f:
                json.dump(d, f)
            status = (statuses or {}).get((setting, n), "exit 0")
            if status is not None:
                with open(os.path.join(folder, setting, f"run{n}.status"), "w", encoding="utf-8") as f:
                    f.write(status + "\n")
            memory = (memories or {}).get((setting, n), "MemAvailable 6000 MiB before the run, from /proc/meminfo")
            if memory is not None:
                with open(os.path.join(folder, setting, f"run{n}.memory"), "w", encoding="utf-8") as f:
                    f.write(memory + "\n")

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
        # The window's assigns answered OK: neither the warm-up's replies nor the drain's.
        self.assertEqual(m["ok_assigns_per_sec"], 500)
        self.assertEqual(m["snapshots"], 2)
        self.assertIs(s["target"], True)
        self.assertIsNone(s["target_why"])
        # The per-run parts of the notes (the leader, the flags) are left out.
        self.assertEqual(s["machine"], "replicas on CPUs 0-1 2-3 4-5; replica data directories on ext4 (findmnt); 16 CPUs")
        self.assertEqual(s["highest_rate"], {"on": 2000, "off": 2000})
        # Every rate counted: the throughput is only known to be at least the highest tried.
        self.assertIn("batching on: at least 2,000 assigns/s (the highest rate tried)", p1.markdown(s))
        self.assertEqual(m["lower_bounds"], [])
        self.assertIn(p1.LIMITS, p1.markdown(s))
        # A reported setting keeps its counted runs too, in summary.json.
        self.assertEqual(s["settings"]["batch-on-500"]["counted_runs"],
                         [{"run": n, "assign_p50_ms": 2.0, "assign_p99_ms": 6.0, "lower_bounds": []} for n in (1, 2, 3)])

    def test_a_quantile_past_the_last_bucket_is_marked_as_a_lower_bound(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            runs[("batch-off-2000", 2)]["server"]["histograms"][p1.COMMIT]["p99"].update(low_ms=4.0, high_ms=None)
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertEqual(s["settings"]["batch-off-2000"]["median"]["lower_bounds"], ["commit_p99_ms"])
        self.assertIn("| batch-off-2000 | 2000.0 | 2.00 / 6.00 / 9.00 | yes | 1.00 / ≥ 4.00 |", p1.markdown(s))

    def test_runs_from_more_than_one_commit_are_not_reported(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            other = runs[("batch-on-250", 1)]
            other["git_commit"] = other["server"]["info"]["git_commit"] = "e" * 40
            runs[("batch-off-250", 2)]["valid"] = False
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertTrue(any("more than one commit" in p for p in s["problems"]))
        # A run that did not count keeps its figures, labelled with the commit and machine
        # set-up it was measured on.
        bad = [p for p in s["problems"] if p.startswith("batch-off-250 run 2: ")]
        self.assertEqual(len(bad), 1)
        self.assertIn("ms, not counted (measured on commit 0123456789ab, replicas on CPUs 0-1 2-3 4-5", bad[0])
        self.assertFalse(any(v["reported"] for v in s["settings"].values()))
        self.assertIsNone(s["target"])
        # Each row and the stop say why, though every run counted.
        self.assertEqual(s["stopped_at"]["on"], (250, "the runs come from more than one commit"))
        md = p1.markdown(s)
        self.assertIn("| batch-on-250 | not reported: the runs come from more than one commit |", md)
        # summary.json does not keep them either, but says they were left out.
        self.assertFalse(any("counted_runs" in v for v in s["settings"].values()))
        self.assertTrue(all(v["counted_runs_left_out"] for v in s["settings"].values()))
        self.assertEqual(s["target_why"], "the runs come from more than one commit")
        self.assertIn("not reported: the runs come from more than one commit\n", md)
        # Their counted runs are not listed beside each other, and the summary says why.
        self.assertIn("Counted runs of settings not reported: not listed, because the runs come from more than one "
                      "commit or machine set-up", md)
        self.assertNotIn("counted; the setting is not reported", md)

    def test_runs_from_more_than_one_machine_are_not_reported(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            other = runs[("batch-off-2000", 3)]
            other["config"]["note"] = other["config"]["note"].replace("16 CPUs", "12 CPUs")
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertTrue(any("more than one machine set-up" in p and "12 CPUs" in p and "16 CPUs" in p
                            for p in s["problems"]), s["problems"])
        self.assertFalse(any(v["reported"] for v in s["settings"].values()))
        self.assertIsNone(s["target"])
        self.assertEqual(s["highest_rate"], {"on": None, "off": None})
        # Each row and the stop say why, though every run counted.
        self.assertEqual(s["stopped_at"]["on"], (250, "the runs come from more than one machine set-up"))
        md = p1.markdown(s)
        self.assertIn("| batch-on-250 | not reported: the runs come from more than one machine set-up |", md)
        self.assertFalse(any("counted_runs" in v for v in s["settings"].values()))
        self.assertTrue(all(v["counted_runs_left_out"] for v in s["settings"].values()))
        self.assertIn("Counted runs of settings not reported: not listed, because the runs come from more than one "
                      "commit or machine set-up", md)
        self.assertNotIn("counted; the setting is not reported", md)

    def test_a_few_censored_assigns_give_lower_bounds_and_keep_a_p99_under_the_limit(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            # Up to 1% of a counted run's schedule can be left unsent: its quantiles are lower bounds.
            runs[("batch-on-1000", 2)]["assign"]["censored"] = 5
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertEqual(s["problems"], [])
        v = s["settings"]["batch-on-1000"]
        self.assertEqual(v["median"]["lower_bounds"], ["assign_p50_ms", "assign_p99_9_ms", "assign_p99_ms"])  # sorted
        self.assertEqual(v["counted_runs"][1]["lower_bounds"], ["assign_p50_ms", "assign_p99_ms"])
        # 5 of 60,000 censored, under 0.9%: the p99.9, 9 ms, bounds the true p99 from above.
        self.assertEqual(v["runs"][1]["assign_p99_upper_ms"], 9.0)
        self.assertIn("| batch-on-1000 | 1000.0 | ≥ 2.00 / ≥ 6.00 / ≥ 9.00 | yes |", p1.markdown(s))
        self.assertEqual(s["highest_rate"], {"on": 2000, "off": 2000})

    def test_too_many_censored_assigns_leave_a_p99_not_shown_under_the_limit(self):
        for censored, under in ((540, True), (541, False)):  # 0.9% of 60,000 is 540
            with self.subTest(censored=censored), tempfile.TemporaryDirectory() as tmp:
                runs = self.all_runs()
                runs[("batch-on-1000", 2)]["assign"]["censored"] = censored
                self.write(tmp, runs)
                s = p1.summarize(tmp)
                self.assertEqual(s["highest_rate"]["on"], 2000 if under else 500)
                if not under:
                    self.assertIsNone(s["settings"]["batch-on-1000"]["runs"][1]["assign_p99_upper_ms"])
                    self.assertEqual(s["stopped_at"]["on"], (1000, "a run's assign p99 was only a lower bound, with no "
                                                                   "upper bound under 500 ms (censored assigns over 0.9% of "
                                                                   "the measured ones, or a reading at the histogram's top), "
                                                                   "so not shown to be under it"))
                    self.assertIn("| batch-on-1000 | 1000.0 | ≥ 2.00 / ≥ 6.00 / ≥ 9.00 | no |", p1.markdown(s))

    def test_a_p99_9_over_the_limit_gives_a_censored_run_no_bound_under_it(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            runs[("batch-on-500", 1)]["assign"]["censored"] = 5
            runs[("batch-on-500", 1)]["assign"]["latency_from_scheduled"]["p99_9_ms"] = 500.0
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertEqual(s["settings"]["batch-on-500"]["runs"][0]["assign_p99_upper_ms"], 500.0)
        self.assertEqual(s["highest_rate"]["on"], 250)
        # the cause named is the one that happened: an upper bound, but not under the limit
        self.assertEqual(s["stopped_at"]["on"], (500, "a run's assign p99 was only a lower bound, with no upper bound "
                                                      "under 500 ms (its upper bound, the p99.9, was 500 ms), so not "
                                                      "shown to be under it"))
        self.assertIs(s["target"], False)
        self.assertEqual(s["target_why"], "run 1's assign p99 was only a lower bound, with no upper bound under 500 ms")
        self.assertIn("): not met: run 1's assign p99 was only a lower bound, with no upper bound under 500 ms\n",
                      p1.markdown(s))

    def test_a_p99_9_at_the_histogram_top_gives_a_censored_run_no_bound_at_all(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            runs[("batch-on-500", 1)]["assign"]["censored"] = 5  # at most 0.9%, so only the top stops the bound
            runs[("batch-on-500", 1)]["assign"]["latency_from_scheduled"]["p99_9_ms"] = 60_000.0
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertIsNone(s["settings"]["batch-on-500"]["runs"][0]["assign_p99_upper_ms"])
        self.assertEqual(s["stopped_at"]["on"], (500, "a run's assign p99 was only a lower bound, with no upper bound "
                                                      "under 500 ms (censored assigns over 0.9% of the measured ones, "
                                                      "or a reading at the histogram's top), so not shown to be under it"))

    def test_values_past_the_histogram_mark_only_a_reading_at_its_top(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            runs[("batch-on-500", 3)]["assign"]["values_beyond_histogram"] = 2
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        # Clamping keeps the order of values: a p99 of 6 ms is exact, and its own upper bound.
        self.assertEqual(s["settings"]["batch-on-500"]["median"]["lower_bounds"], [])
        self.assertEqual(s["settings"]["batch-on-500"]["runs"][2]["assign_p99_upper_ms"], 6.0)
        self.assertIs(s["target"], True)
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            runs[("batch-on-500", 3)]["assign"]["values_beyond_histogram"] = 2
            runs[("batch-on-500", 3)]["assign"]["latency_from_scheduled"].update(p99_ms=60000.0, p99_9_ms=60000.0)
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        r = s["settings"]["batch-on-500"]["runs"][2]
        self.assertEqual((r["lower_bounds"], r["assign_p99_upper_ms"]), (["assign_p99_ms", "assign_p99_9_ms"], None))
        self.assertIs(s["target"], False)

    def test_a_counted_run_of_a_setting_not_reported_is_marked_as_a_lower_bound(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            runs[("batch-off-1000", 2)]["valid"] = False
            runs[("batch-off-1000", 3)]["assign"]["censored"] = 2
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        md = p1.markdown(s)
        self.assertIn("- batch-off-1000 run 1: assign p50 / p99 2.00 / 6.00 ms, counted; the setting is not reported", md)
        self.assertIn("- batch-off-1000 run 3: assign p50 / p99 ≥ 2.00 / ≥ 6.00 ms, counted; the setting is not reported", md)

    def test_the_counted_runs_of_a_setting_not_reported_keep_their_latency(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            runs[("batch-off-1000", 2)]["valid"] = False
            runs[("batch-off-1000", 3)]["assign"]["latency_from_scheduled"].update(p50_ms=40.0, p99_ms=90.0)
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        v = s["settings"]["batch-off-1000"]
        self.assertFalse(v["reported"])
        self.assertEqual([r["run"] for r in v["counted_runs"]], [1, 3])
        md = p1.markdown(s)
        self.assertIn("- batch-off-1000 run 1: assign p50 / p99 2.00 / 6.00 ms, counted; the setting is not reported", md)
        self.assertIn("- batch-off-1000 run 3: assign p50 / p99 40.00 / 90.00 ms, counted; the setting is not reported", md)
        self.assertNotIn("batch-off-500 run 1: assign p50 / p99", md)  # reported settings are in the table

    def test_a_not_counted_latency_without_censored_assigns_is_not_a_lower_bound(self):
        a = {"latency_from_scheduled": {"p50_ms": 2.0, "p99_ms": 6.0}, "censored": 0, "errors": {}}
        self.assertEqual(p1.not_counted_latency(a), "assign p50 / p99 2.00 / 6.00 ms, not counted")
        a["values_beyond_histogram"] = 3
        # Clamping keeps the order of values: quantiles under the histogram's top are exact.
        self.assertEqual(p1.not_counted_latency(a), "assign p50 / p99 2.00 / 6.00 ms, not counted "
                                                    "(3 values past the histogram)")
        a["latency_from_scheduled"]["p99_ms"] = 60000.0
        self.assertEqual(p1.not_counted_latency(a), "assign p50 / p99 2.00 / ≥ 60000.00 ms, not counted "
                                                    "(3 values past the histogram, so the marked one is a lower bound)")
        a["latency_from_scheduled"]["p99_ms"] = 6.0
        a["values_beyond_histogram"], a["errors"] = 0, {"Unavailable": 4}
        self.assertEqual(p1.not_counted_latency(a), "assign p50 / p99 2.00 / 6.00 ms, not counted (4 answered with an error)")

    def test_the_snapshot_counts_are_the_runs_own(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            runs[("batch-on-250", 2)]["server"]["histograms"][p1.SNAPSHOT] = {"count": 0}
            runs[("batch-off-2000", 1)]["server"]["histograms"][p1.SNAPSHOT]["count"] = 31
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertEqual(s["problems"], [])
        self.assertEqual(s["snapshot_counts"], [0, 31])
        self.assertEqual(s["no_snapshot"], ["batch-on-250"])
        md = p1.markdown(s)
        self.assertIn("Snapshots taken per run of a reported setting: 0 to 31. A run took no snapshot (or reported no "
                      "snapshot histogram), so gave no snapshot time, in: batch-on-250.", md)
        self.assertNotIn("about 30", md)

    def test_the_throughput_caption_states_the_figure_and_the_limit(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            runs[("batch-off-1000", 1)]["assign"]["latency_from_scheduled"]["p99_ms"] = 900.0
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        c = p1.throughput_caption(s)
        self.assertIn("under 500 ms, a provisional limit", c)
        self.assertIn("batching on, at least 2,000 assigns/s (the highest rate tried); batching off, 500 assigns/s; "
                      "at 1,000, a run's assign p99 was not under 500 ms.", c)
        # The line goes on past the limit, and the points over it are the ones to draw hollow.
        self.assertEqual(p1.series(s, "off", "ok_assigns_per_sec")[0], [250, 500, 1000, 2000])
        self.assertEqual(p1.over_limit(s, "off", "ok_assigns_per_sec"), ([1000], [1000]))
        # A median under the limit with one run over it is still marked.
        self.assertLess(s["settings"]["batch-off-1000"]["median"]["assign_p99_ms"], 500)
        self.assertEqual(p1.over_limit(s, "off", "assign_p99_ms")[0], [1000])
        self.assertEqual(p1.over_limit(s, "on", "assign_p99_ms"), ([], []))

    def test_the_highest_rate_stops_at_the_first_setting_not_reported(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            runs[("batch-off-1000", 2)]["valid"] = False
            runs[("batch-off-1000", 2)]["invalid_because"] = ["in-flight bound reached"]
            runs[("batch-off-1000", 2)]["assign"]["errors"] = {"DeadlineExceeded": 20000}
            runs[("batch-off-1000", 2)]["assign"]["censored"] = 10000
            self.write(tmp, runs, {("batch-on-250", 1): "exit 1"})
            s = p1.summarize(tmp)
        self.assertEqual(s["highest_rate"], {"on": None, "off": 500})
        self.assertIn("batching off: 500 assigns/s", p1.markdown(s))
        # What a run that did not count measured is listed, its latency too, marked as not
        # counted: the end of the latency-versus-rate curve.
        # Its latency is a lower bound: censored assigns count only the time until the run
        # gave up on them.
        self.assertIn("batch-off-1000 run 2: the run is invalid: ['in-flight bound reached']; "
                      "500.0 assigns/s answered OK in the window, not counted; "
                      "assign p50 / p99 ≥ 2.00 / ≥ 6.00 ms, not counted (10000 censored, 20000 answered with an error, "
                      "so these are lower bounds)", s["problems"])
        self.assertIn("batch-on-250 run 1: tools/assigntest.sh did not end cleanly: exit 1; "
                      "250.0 assigns/s answered OK in the window, not counted; "
                      "assign p50 / p99 2.00 / 6.00 ms, not counted", s["problems"])

    def test_a_run_short_of_the_target_fails_it(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            runs[("batch-on-500", 3)] = run("batch-on-500", 3, ok_per_sec=490)
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertIs(s["target"], False)
        self.assertEqual(s["target_why"], "run 3 answered 490.0 assigns/s OK, under 99% of 500")

    def test_a_setting_with_a_run_that_does_not_count_is_not_reported(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            bad = copy.deepcopy(runs[("batch-off-250", 2)])
            bad["valid"] = False
            runs[("batch-off-250", 2)] = bad
            del runs[("batch-on-2000", 3)]
            self.write(tmp, runs)
            with open(os.path.join(tmp, "batch-on-2000", "run3.status"), "w", encoding="utf-8") as f:
                f.write("exit 1, no result; see the log\n")
            s = p1.summarize(tmp)
        self.assertFalse(s["settings"]["batch-off-250"]["reported"])
        self.assertFalse(s["settings"]["batch-on-2000"]["reported"])
        self.assertTrue(s["settings"]["batch-on-250"]["reported"])
        self.assertEqual(len(s["problems"]), 2)
        self.assertIn("batch-on-2000 run 3: no result (exit 1, no result; see the log)", s["problems"])
        # With every run from one commit and machine set-up, no run's figures are labelled.
        self.assertFalse(any("measured on commit" in p for p in s["problems"]))

    def test_a_not_counted_run_from_another_commit_is_labelled_though_not_mixed(self):
        # The runner stops on a run built from another commit, but its run file stays in the
        # attempt; if it is also invalid, its figures must still say which commit they are.
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            other = runs[("batch-on-2000", 1)]
            other["valid"] = False
            other["git_commit"] = other["server"]["info"]["git_commit"] = "e" * 40
            same = runs[("batch-on-2000", 2)]
            same["valid"] = False
            self.write(tmp, runs, statuses={("batch-on-2000", 1): f"exit 3; built from {'e' * 40}, not {COMMIT}"})
            s = p1.summarize(tmp)
        self.assertFalse(s["mixed"])
        self.assertEqual(s["commits"], [COMMIT])
        [p] = [p for p in s["problems"] if p.startswith("batch-on-2000 run 1: ")]
        self.assertIn("ms, not counted (measured on commit eeeeeeeeeeee, replicas on CPUs 0-1 2-3 4-5", p)
        # A run from the counted runs' commit is not labelled.
        [p] = [p for p in s["problems"] if p.startswith("batch-on-2000 run 2: ")]
        self.assertNotIn("measured on commit", p)

    def test_a_not_counted_run_with_another_go_is_labelled_with_it(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            for d in runs.values():
                d["go_version"] = "go1.26.12"
            other = runs[("batch-on-2000", 1)]
            other["valid"] = False
            other["go_version"] = "go1.26.11"
            same = runs[("batch-on-2000", 2)]
            same["valid"] = False
            self.write(tmp, runs, statuses={("batch-on-2000", 1): "exit 3; the Go set-up changed during the run"})
            with open(os.path.join(tmp, "go-setup"), "w", encoding="utf-8") as f:
                f.write("go version go1.26.12 linux/amd64\n")
            s = p1.summarize(tmp)
        self.assertFalse(s["mixed"])
        [p] = [p for p in s["problems"] if p.startswith("batch-on-2000 run 1: ")]
        self.assertIn("ms, not counted (measured on commit 0123456789ab, built with go1.26.11, the Go set-up changed "
                      "during the run, replicas on CPUs", p)
        [p] = [p for p in s["problems"] if p.startswith("batch-on-2000 run 2: ")]
        self.assertNotIn("measured on commit", p)

    def test_a_not_counted_run_stopped_for_its_go_set_up_is_labelled_with_the_status(self):
        # The Go set-up covers more than the version (GOFLAGS, GOAMD64 and others), so a run
        # the runner stopped on for it is labelled even when its version is the attempt's.
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            for d in runs.values():
                d["go_version"] = "go1.26.12"
            for n in (1, 2, 3):
                runs[("batch-on-2000", n)]["valid"] = False
            changed = "exit 3; the Go set-up changed during the run"
            refused = ("exit 3; the Go set-up after the run was refused or could not be read; "
                       "see go-after-batch-on-2000-run2 in the evidence folder")
            self.write(tmp, runs, statuses={("batch-on-2000", 1): changed, ("batch-on-2000", 2): refused})
            with open(os.path.join(tmp, "go-setup"), "w", encoding="utf-8") as f:
                f.write("go version go1.26.12 linux/amd64\n")
            s = p1.summarize(tmp)
        self.assertFalse(s["mixed"])
        [p] = [p for p in s["problems"] if p.startswith("batch-on-2000 run 1: ")]
        self.assertIn("(measured on commit 0123456789ab, the Go set-up changed during the run, replicas on CPUs", p)
        self.assertNotIn("built with", p)
        [p] = [p for p in s["problems"] if p.startswith("batch-on-2000 run 2: ")]
        self.assertIn("(measured on commit 0123456789ab, the Go set-up after the run was refused or could not be "
                      "read; see go-after-batch-on-2000-run2 in the evidence folder, replicas on CPUs", p)
        [p] = [p for p in s["problems"] if p.startswith("batch-on-2000 run 3: ")]
        self.assertNotIn("measured on commit", p)

    def test_a_not_counted_run_on_another_machine_set_up_is_labelled_though_not_mixed(self):
        # "mixed" is worked out from the counted runs only, so a not-counted run from another
        # machine set-up (a first call before a kernel update, say) must be labelled itself.
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            other = runs[("batch-on-2000", 1)]
            other["valid"] = False
            other["config"]["note"] = other["config"]["note"].replace("16 CPUs", "12 CPUs")
            runs[("batch-on-2000", 2)]["valid"] = False
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertFalse(s["mixed"])
        [p] = [p for p in s["problems"] if p.startswith("batch-on-2000 run 1: ")]
        self.assertIn("ms, not counted (measured on commit 0123456789ab, replicas on CPUs", p)
        self.assertIn("12 CPUs)", p)
        [p] = [p for p in s["problems"] if p.startswith("batch-on-2000 run 2: ")]
        self.assertNotIn("measured on commit", p)

    def test_a_not_counted_run_with_no_go_version_says_so(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            for d in runs.values():
                d["go_version"] = "go1.26.12"
            other = runs[("batch-on-2000", 1)]
            other["valid"] = False
            del other["go_version"]
            self.write(tmp, runs)
            with open(os.path.join(tmp, "go-setup"), "w", encoding="utf-8") as f:
                f.write("go version go1.26.12 linux/amd64\n")
            s = p1.summarize(tmp)
        [p] = [p for p in s["problems"] if p.startswith("batch-on-2000 run 1: ")]
        self.assertIn("(measured on commit 0123456789ab, Go not recorded, replicas on CPUs", p)

    def test_with_no_run_counted_every_not_counted_run_is_labelled(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            for d in runs.values():
                d["valid"] = False
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertEqual(s["commits"], [])
        figures = [p for p in s["problems"] if "not counted" in p]
        self.assertEqual(len(figures), len(runs))
        self.assertTrue(all("(measured on commit 0123456789ab, " in p for p in figures))

    def test_an_unreadable_result_does_not_put_its_path_in_the_summary(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            self.write(tmp, runs)
            os.remove(os.path.join(tmp, "batch-on-250", "run1.json"))
            os.mkdir(os.path.join(tmp, "batch-on-250", "run1.json"))  # a folder: opening it fails with an OSError
            s = p1.summarize(tmp)
        bad = [p for p in s["problems"] if p.startswith("batch-on-250 run 1:")]
        self.assertEqual(len(bad), 1)
        self.assertIn("unreadable result:", bad[0])
        self.assertNotIn(os.path.basename(tmp), str(s))  # the folder's random name

    def test_a_result_that_is_not_an_object_is_listed_not_a_crash(self):
        with tempfile.TemporaryDirectory() as tmp:
            self.write(tmp, self.all_runs())
            with open(os.path.join(tmp, "batch-on-250", "run2.json"), "w", encoding="utf-8") as f:
                json.dump([1, 2], f)
            s = p1.summarize(tmp)
        self.assertIn("batch-on-250 run 2: unreadable result: AttributeError", s["problems"])

    def test_a_chart_line_stops_at_the_first_rate_not_reported(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            runs[("batch-on-1000", 1)]["valid"] = False
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertEqual(p1.series(s, "on", "ok_assigns_per_sec"), ([250, 500], [250, 500]))
        self.assertEqual(p1.series(s, "off", "ok_assigns_per_sec")[0], [250, 500, 1000, 2000])
        self.assertEqual(s["highest_rate"]["on"], 500)

    def test_the_highest_rate_stops_where_a_runs_p99_is_not_under_the_limit(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            # At the limit is not under it.
            runs[("batch-on-1000", 2)]["assign"]["latency_from_scheduled"]["p99_ms"] = float(p1.LATENCY_P99_LIMIT_MS)
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertEqual(s["problems"], [])
        self.assertEqual(s["highest_rate"], {"on": 500, "off": 2000})
        self.assertEqual(s["stopped_at"]["on"], (1000, "a run's assign p99 was not under 500 ms"))
        self.assertIsNone(s["stopped_at"]["off"])
        md = p1.markdown(s)
        self.assertIn("p99 under 500 ms, batching on: 500 assigns/s; at 1,000, a run's assign p99 was not under 500 ms", md)
        # The curve goes on past the limit: the setting still counts, and is shown.
        self.assertTrue(s["settings"]["batch-on-1000"]["reported"])
        self.assertIn("| batch-on-1000 | 1000.0 | 2.00 / 6.00 / 9.00 | no |", md)
        self.assertEqual(p1.series(s, "on", "assign_p99_ms")[0], [250, 500, 1000, 2000])

    def test_a_p99_just_under_the_limit_keeps_the_rate(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            for n in range(1, p1.RUNS + 1):
                runs[("batch-off-2000", n)]["assign"]["latency_from_scheduled"]["p99_ms"] = p1.LATENCY_P99_LIMIT_MS - 0.1
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertEqual(s["highest_rate"], {"on": 2000, "off": 2000})

    def test_a_run_whose_p99_is_not_under_the_limit_fails_the_target(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            runs[("batch-on-500", 3)]["assign"]["latency_from_scheduled"]["p99_ms"] = 800.0
            self.write(tmp, runs)
            s = p1.summarize(tmp)
        self.assertIs(s["target"], False)
        self.assertIn("and its assign p99 under 500 ms): not met: run 3's assign p99 was not under 500 ms\n",
                      p1.markdown(s))

    def test_a_run_without_a_p99_is_not_under_the_limit(self):
        self.assertTrue(p1.over_latency_limit({"assign_p99_ms": None}))
        self.assertTrue(p1.over_latency_limit({}))
        self.assertFalse(p1.over_latency_limit({"assign_p99_ms": 6.0}))

    def test_the_latency_limit_is_the_proposed_500_ms(self):
        # Provisional, proposed in the notes; a change to it is a change to the notes too.
        self.assertEqual(p1.LATENCY_P99_LIMIT_MS, 500)

    def test_a_run_whose_memory_figure_is_not_the_machine_s_does_not_count(self):
        with tempfile.TemporaryDirectory() as tmp:
            self.write(tmp, self.all_runs(), memories={
                ("batch-on-500", 1): "MemAvailable 8000 MiB before the run, from PHASE1_MEMINFO (a test)",
                ("batch-off-250", 2): None})
            s = p1.summarize(tmp)
            self.assertIn("batch-on-500 run 1: the memory figure before the run is not from /proc/meminfo: "
                          "MemAvailable 8000 MiB before the run, from PHASE1_MEMINFO (a test)", [p.split("; ")[0] for p in s["problems"]])
            self.assertIn("batch-off-250 run 2: the memory figure before the run is not from /proc/meminfo: not recorded",
                          [p.split("; ")[0] for p in s["problems"]])
            self.assertFalse(s["settings"]["batch-on-500"]["reported"])
            self.assertIsNone(s["target"])
            self.assertEqual(p1.main(["summarize_phase1.py", "--check", os.path.join(tmp, "batch-on-500", "run1.json"), "batch-on-500"]), 1)
            self.assertEqual(p1.main(["summarize_phase1.py", "--check", os.path.join(tmp, "batch-on-500", "run2.json"), "batch-on-500"]), 0)

    def test_every_attempt_is_listed(self):
        with tempfile.TemporaryDirectory() as tmp:
            for name, started, change in (("bbbbbbbbbbbb", "2027-01-02T10:00:00Z", None),
                                          ("aaaaaaaaaaaa", "2027-01-03T10:00:00Z", ("batch-on-500", 3))):
                runs = self.all_runs()
                if change:
                    runs[change] = run(*change, ok_per_sec=490)
                self.write(os.path.join(tmp, name), runs)
                with open(os.path.join(tmp, name, "attempt-started"), "w", encoding="utf-8") as f:
                    f.write(started + "\n")
            runs = self.all_runs()
            del runs[("batch-on-500", 1)]
            self.write(os.path.join(tmp, "cccccccccccc"), runs)  # no start recorded; one run missing
            rows = [x for x in p1.attempts(tmp, "aaaaaaaaaaaa").splitlines() if x.startswith("| ") and "Commit" not in x]
        self.assertEqual(rows, ["| cccccccccccc | unknown | 23 of 24 | not reported |",
                                "| bbbbbbbbbbbb | 2027-01-02T10:00:00Z | 24 of 24 | met |",
                                "| aaaaaaaaaaaa (reported here) | 2027-01-03T10:00:00Z | 24 of 24 | not met |"])

    def test_the_summary_says_which_evidence_folder_and_go_set_up(self):
        with tempfile.TemporaryDirectory() as tmp:
            self.write(tmp, self.all_runs())
            self.assertIn("Evidence folder: not recorded", p1.markdown(p1.summarize(tmp)))
            for name, text in (("evidence-folder", "PHASE1_EVIDENCE\n"), ("go-setup", "go version go0.0 fake/amd64; x\n")):
                with open(os.path.join(tmp, name), "w", encoding="utf-8") as f:
                    f.write(text)
            md = p1.markdown(p1.summarize(tmp))
            self.assertIn("Evidence folder: one set by PHASE1_EVIDENCE, for the script's tests: these runs are not a measurement", md)
            self.assertIn("Go: go version go0.0 fake/amd64; x", md)
            with open(os.path.join(tmp, "evidence-folder"), "w", encoding="utf-8") as f:
                f.write("default\n")
            self.assertIn("Evidence folder: the default one", p1.markdown(p1.summarize(tmp)))

    def test_the_attempts_say_which_folder_they_cover(self):
        with tempfile.TemporaryDirectory() as tmp:
            self.assertIn("recorded in the default evidence folder", p1.attempts(tmp, "aaaaaaaaaaaa", "default"))
            other = p1.attempts(tmp, "aaaaaaaaaaaa", "PHASE1_EVIDENCE")
            self.assertIn("set by PHASE1_EVIDENCE", other)
            self.assertIn("attempts recorded in any other folder are not listed", other)
            self.assertIn("is not known", p1.attempts(tmp, "aaaaaaaaaaaa"))

    def test_the_target_is_not_reported_without_its_setting(self):
        with tempfile.TemporaryDirectory() as tmp:
            runs = self.all_runs()
            del runs[("batch-on-500", 1)]
            self.write(tmp, runs)
            self.assertIsNone(p1.summarize(tmp)["target"])


if __name__ == "__main__":
    unittest.main()
