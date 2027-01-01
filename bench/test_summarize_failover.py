"""Tests of bench/summarize_failover.py's rules (the chart's are in check_plot_failover.py).

    python3 -m unittest bench/test_summarize_failover.py
"""

from __future__ import annotations

import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import summarize_failover as sf  # noqa: E402

COMMIT = "a" * 40


def write_run(base, n, first=800.0, tick="100ms", ticks=10, problems=(), status="exit 0", commit=COMMIT,
              machine="kernel k; cpu; 16000 MiB memory; CPUs 0-7 of 16; data on ext4", unavailable=None, csv=True):
    d = os.path.join(base, f"run{n}")
    os.makedirs(d, exist_ok=True)
    with open(os.path.join(d, "run.status"), "w") as f:
        f.write(status + "\n")
    if commit is not None:
        with open(os.path.join(d, "commit"), "w") as f:
            f.write(commit + "\n")
    if machine is not None:
        with open(os.path.join(d, "machine"), "w") as f:
            f.write(machine + "\n")
    rep = {"Name": "leader killed", "Tick": tick, "ElectionTicks": ticks, "Lagging": 3, "Report": {"Problems": list(problems)},
           "ElectionMs": 500.0, "FirstAnsweredMs": first, "UnavailableMs": first + 200 if unavailable is None else unavailable,
           "LongestGapMs": first + 50,
           "CatchUp": {"RestartedMs": -3000.0, "AnsweredMs": -2000.0, "Installs": [{"AtMs": -2500.0, "Index": 321}]}}
    with open(os.path.join(d, sf.REPORT), "w") as f:
        json.dump(rep, f)
    if csv:
        with open(os.path.join(d, sf.OPS), "w") as f:
            f.write("client,kind,key,start_ms,end_ms,outcome,code\n0,assign,k,10.000,20.000,1,OK\n")
    return d


class Rules(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.base = self.tmp.name

    def tearDown(self):
        self.tmp.cleanup()

    def all_runs(self, **kw):
        for n in range(1, sf.RUNS + 1):
            write_run(self.base, n, first=700.0 + 10 * n, **kw)

    def test_ten_good_runs_meet_the_target(self):
        self.all_runs()
        s = sf.summarize(self.base)
        self.assertTrue(s["target_met"])
        self.assertTrue(s["every_client_within_target"])
        self.assertEqual(s["counted"], sf.RUNS)
        self.assertEqual(s["drawn"], 5)  # the lower of the two middle ones
        self.assertEqual(s["median"]["FirstAnsweredMs"], 755.0)
        self.assertNotIn("problems", s)

    def test_one_run_at_2_s_misses_the_target(self):
        self.all_runs()
        write_run(self.base, 4, first=sf.TARGET_MS)
        self.assertIs(sf.summarize(self.base)["target_met"], False)

    def test_every_client_is_judged_apart(self):
        self.all_runs()
        write_run(self.base, 2, first=900.0, unavailable=sf.TARGET_MS + 1)
        s = sf.summarize(self.base)
        self.assertIs(s["target_met"], True)
        self.assertIs(s["every_client_within_target"], False)

    def test_a_missing_run_leaves_the_target_unjudged(self):
        for n in range(1, sf.RUNS):
            write_run(self.base, n)
        s = sf.summarize(self.base)
        self.assertIsNone(s["target_met"])
        self.assertIn("only 9 of 10 runs count", s["problems"][0])

    def test_a_run_at_the_test_tick_does_not_count(self):
        d = write_run(self.base, 1, tick="250ms")
        self.assertTrue(any("not at production's timing" in p for p in sf.problems(d)))

    def test_a_run_at_other_election_ticks_does_not_count(self):
        d = write_run(self.base, 1, ticks=50)
        self.assertTrue(any("not at production's timing" in p for p in sf.problems(d)))

    def test_a_run_with_problems_does_not_count(self):
        d = write_run(self.base, 1, problems=["the leader was not killed"])
        self.assertTrue(any("found problems" in p for p in sf.problems(d)))

    def test_a_failed_test_does_not_count(self):
        d = write_run(self.base, 1, status="exit 1; see x in the evidence folder")
        self.assertTrue(any("not 'exit 0'" in p for p in sf.problems(d)))

    def test_no_commit_no_machine_no_calls(self):
        d = write_run(self.base, 1, commit=None, machine=None, csv=False)
        p = sf.problems(d)
        for want in ("no commit", "no machine", f"no {sf.OPS}"):
            self.assertIn(want, p)

    def test_a_malformed_commit_does_not_count(self):
        d = write_run(self.base, 1, commit="not-a-commit")
        self.assertIn("no commit", sf.problems(d))

    def test_a_time_that_is_not_a_number_does_not_count(self):
        d = write_run(self.base, 1)
        with open(os.path.join(d, sf.REPORT)) as f:
            rep = json.load(f)
        rep["FirstAnsweredMs"] = True
        with open(os.path.join(d, sf.REPORT), "w") as f:
            json.dump(rep, f)
        self.assertTrue(any("FirstAnsweredMs is not a time" in p for p in sf.problems(d)))

    def test_runs_from_two_commits_report_nothing(self):
        self.all_runs()
        write_run(self.base, 3, commit="b" * 40)
        s = sf.summarize(self.base)
        self.assertIn("2 commits", s["problems"][0])
        self.assertNotIn("target_met", s)

    def test_runs_from_two_machines_report_nothing(self):
        self.all_runs()
        write_run(self.base, 3, machine="another")
        s = sf.summarize(self.base)
        self.assertIn("2 machine set-ups", s["problems"][0])
        self.assertNotIn("target_met", s)


if __name__ == "__main__":
    unittest.main()
