"""Checks of bench/plot_failover.py's drawing: both charts are drawn from a full summary.

    python -m unittest bench/check_plot_failover.py   # needs matplotlib (bench/requirements.txt)

Not named test_*.py, so that CI's bench job, which has no matplotlib, does not skip them
quietly: they are run by hand before the charts are drawn, as the charts themselves are.
What the charts may be drawn from (summarize_failover.drawable) needs no matplotlib, and
its refusals are tested in CI (test_summarize_failover.py).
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
        for n in range(1, sf.RUNS + 1):
            write_run(self.base, n)
        with open(os.path.join(self.base, "summary.json"), "w") as f:
            json.dump(sf.summarize(self.base), f)

    def tearDown(self):
        self.tmp.cleanup()

    def test_the_timeline_is_drawn(self):
        fig = self.plot.timeline(*sf.drawable(self.base))
        caption = fig.texts[-1].get_text().replace("\n", " ")
        self.assertIn("the lower of the two middle runs", caption)
        self.assertIn("Each bar is one try of a call", caption)

    def test_the_catch_up_is_drawn_with_the_test_s_wait_marked(self):
        fig = self.plot.catch_up(*sf.drawable(self.base))
        labels = " ".join(t.get_text() for t in fig.axes[0].texts)
        self.assertIn("first write sent", labels)
        self.assertIn("first write answered", labels)
        self.assertNotIn("caught up", labels)  # the answer only bounds the catch-up's end

    def test_the_captions_take_the_settings_from_the_report(self):
        s, rep, ops = sf.drawable(self.base)
        rep.update(SnapshotEvery=7, KeepEntries=9, TryTimeoutMs=123.0, DataFS="XFS")
        caption = self.plot.catch_up(s, rep, ops).texts[-1].get_text() + self.plot.timeline(s, rep, ops).texts[-1].get_text()
        for want in ("every 7 entries", "9 kept", "123 ms", "data on XFS"):
            self.assertIn(want, caption.replace("\n", " "))


if __name__ == "__main__":
    unittest.main()
