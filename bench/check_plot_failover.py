"""Tests of bench/plot_failover.py's refusals: it draws only a summary that reports in full.

    python -m unittest bench/check_plot_failover.py   # needs matplotlib (bench/requirements.txt)

Not named test_*.py, so that CI's bench job, which has no matplotlib, does not skip them
quietly: they are run by hand before the chart is drawn, as the chart itself is.
"""

from __future__ import annotations

import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import summarize_failover as sf  # noqa: E402
from test_summarize_failover import write_run  # noqa: E402


class Plot(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.base = self.tmp.name
        import plot_failover  # needs matplotlib: no skipping, an import error fails the run
        self.plot = plot_failover

    def tearDown(self):
        self.tmp.cleanup()

    def summary(self):
        s = sf.summarize(self.base)
        with open(os.path.join(self.base, "summary.json"), "w") as f:
            json.dump(s, f)
        return s

    def test_a_full_summary_is_drawn(self):
        for n in range(1, sf.RUNS + 1):
            write_run(self.base, n)
        self.summary()
        s, rep, ops = self.plot.load(self.base)
        self.assertEqual(len(ops), 1)
        self.plot.timeline(s, rep, ops)

    def test_a_summary_not_in_full_is_not_drawn(self):
        for n in range(1, sf.RUNS):
            write_run(self.base, n)
        self.summary()
        with self.assertRaisesRegex(ValueError, "does not report in full"):
            self.plot.load(self.base)

    def test_both_charts_are_drawn(self):
        for n in range(1, sf.RUNS + 1):
            write_run(self.base, n)
        self.summary()
        s, rep, ops = self.plot.load(self.base)
        self.plot.catch_up(s, rep, ops)

    def test_a_drawn_run_without_a_snapshot_install_is_not_drawn(self):
        for n in range(1, sf.RUNS + 1):
            write_run(self.base, n)
        s = self.summary()
        path = os.path.join(self.base, f"run{s['drawn']}", sf.REPORT)
        with open(path) as f:
            rep = json.load(f)
        rep["CatchUp"]["Installs"] = []
        with open(path, "w") as f:
            json.dump(rep, f)
        with self.assertRaisesRegex(ValueError, "no snapshot catch-up to draw"):
            self.plot.load(self.base)

    def test_a_drawn_run_changed_since_the_summary_is_not_drawn(self):
        for n in range(1, sf.RUNS + 1):
            write_run(self.base, n)
        s = self.summary()
        write_run(self.base, s["drawn"], tick="250ms")
        with self.assertRaisesRegex(ValueError, "the drawn run does not count"):
            self.plot.load(self.base)

    def test_a_drawn_run_whose_follower_never_answered_is_not_drawn(self):
        # The failure test leaves the answer's time unset, the zero time, if the follower
        # never answered: far below zero in milliseconds from the kill.
        for n in range(1, sf.RUNS + 1):
            write_run(self.base, n)
        s = self.summary()
        path = os.path.join(self.base, f"run{s['drawn']}", sf.REPORT)
        with open(path) as f:
            rep = json.load(f)
        rep["CatchUp"]["AnsweredMs"] = -6.4e13
        with open(path, "w") as f:
            json.dump(rep, f)
        with self.assertRaisesRegex(ValueError, "no snapshot catch-up to draw"):
            self.plot.load(self.base)

    def test_a_drawn_run_without_calls_is_not_drawn(self):
        for n in range(1, sf.RUNS + 1):
            write_run(self.base, n)
        s = self.summary()
        with open(os.path.join(self.base, f"run{s['drawn']}", sf.OPS), "w") as f:
            f.write("client,kind,key,start_ms,end_ms,outcome,code\n")
        with self.assertRaisesRegex(ValueError, "the drawn run has no calls"):
            self.plot.load(self.base)


if __name__ == "__main__":
    unittest.main()
