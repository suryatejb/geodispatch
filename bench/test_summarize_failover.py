"""Tests of bench/summarize_failover.py's rules, and of what the charts may be drawn from
(drawable); the drawing itself is checked by hand (check_plot_failover.py).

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
              machine="kernel k; cpu; 16000 MiB memory; CPUs 0-7 of 16", unavailable=None, csv=True,
              clocks="wall 31.2 monotonic 31.1", binary="built by failover.sh from {commit}",
              memory="MemAvailable 6000 MiB before the run, from /proc/meminfo"):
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
    if clocks is not None:
        with open(os.path.join(d, "clocks"), "w") as f:
            f.write(clocks + "\n")
    if binary is not None:
        with open(os.path.join(d, "binary"), "w") as f:
            f.write(binary.format(commit=commit) + "\n")
    if memory is not None:
        with open(os.path.join(d, "memory"), "w") as f:
            f.write(memory + "\n")
    rep = {"Name": "leader killed", "Tick": tick, "ElectionTicks": ticks, "Lagging": 3, "Report": {"Problems": list(problems)},
           "ElectionMs": 500.0, "FirstAnsweredMs": first, "UnavailableMs": first + 200 if unavailable is None else unavailable,
           "LongestGapMs": first + 50, "SnapshotEvery": 20, "KeepEntries": 100, "TryTimeoutMs": 300.0, "DataFS": "ext4",
           "CatchUp": {"RestartedMs": -3000.0, "SentMs": -1950.0, "AnsweredMs": -1800.0,
                       "Installs": [{"AtMs": -2500.0, "Index": 321}]}}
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
        self.assertIn("2 commits", s.get("problems", [""])[0])
        self.assertNotIn("target_met", s)

    def test_runs_from_two_machines_report_nothing(self):
        self.all_runs()
        write_run(self.base, 3, machine="another")
        s = sf.summarize(self.base)
        self.assertIn("2 machine set-ups", s.get("problems", [""])[0])
        self.assertNotIn("target_met", s)

    def test_a_run_whose_clocks_disagree_does_not_count(self):
        d = write_run(self.base, 1, clocks="wall 95.0 monotonic 31.0")
        self.assertTrue(any("the clocks disagree" in p for p in sf.problems(d)))
        self.assertEqual(sf.problems(write_run(self.base, 2, clocks="wall 33.0 monotonic 31.0")), [])

    def test_a_run_without_clocks_does_not_count(self):
        self.assertIn("no clocks", sf.problems(write_run(self.base, 1, clocks=None)))

    def test_a_run_without_its_settings_does_not_count(self):
        d = write_run(self.base, 1)
        with open(os.path.join(d, sf.REPORT)) as f:
            rep = json.load(f)
        del rep["KeepEntries"], rep["DataFS"]
        with open(os.path.join(d, sf.REPORT), "w") as f:
            json.dump(rep, f)
        p = sf.problems(d)
        self.assertTrue(any("KeepEntries is not recorded" in x for x in p))
        self.assertIn("the data's file system is not recorded", p)

    def test_a_run_whose_binary_failover_sh_did_not_build_does_not_count(self):
        d = write_run(self.base, 1, binary="given by FAILOVER_TEST_BIN (a test of this script)")
        self.assertTrue(any("the binary was not built by failover.sh" in p for p in sf.problems(d)))
        d = write_run(self.base, 2, binary="built by failover.sh from " + "b" * 40)  # another commit
        self.assertTrue(any("the binary was not built by failover.sh" in p for p in sf.problems(d)))
        self.assertTrue(any("the binary was not built by failover.sh" in p for p in sf.problems(write_run(self.base, 3, binary=None))))

    def test_a_run_whose_memory_figure_is_not_the_machine_s_does_not_count(self):
        d = write_run(self.base, 1, memory="MemAvailable 6000 MiB before the run, from FAILOVER_MEMINFO (a test)")
        self.assertTrue(any("the memory figure is not from /proc/meminfo" in p for p in sf.problems(d)))
        self.assertTrue(any("the memory figure is not from /proc/meminfo" in p for p in sf.problems(write_run(self.base, 2, memory=None))))

    def test_runs_with_two_sets_of_settings_report_nothing(self):
        for n in range(1, sf.RUNS + 1):
            d = write_run(self.base, n)
        with open(os.path.join(d, sf.REPORT)) as f:
            rep = json.load(f)
        rep["DataFS"] = "XFS"
        with open(os.path.join(d, sf.REPORT), "w") as f:
            json.dump(rep, f)
        s = sf.summarize(self.base)
        self.assertIn("2 sets of settings", s.get("problems", [""])[0])
        self.assertNotIn("target_met", s)

    def test_every_attempt_is_listed(self):
        for c, first, started in (("b" * 40, 800.0, "2027-01-02T10:00:00Z"), ("a" * 40, 2500.0, "2027-01-03T10:00:00Z")):
            for n in range(1, sf.RUNS + 1):
                write_run(os.path.join(self.base, c[:12]), n, first=first, commit=c)
            with open(os.path.join(self.base, c[:12], "attempt-started"), "w") as f:
                f.write(started + "\n")
        os.makedirs(os.path.join(self.base, "cccccccccccc"))
        out = sf.attempts(self.base, "aaaaaaaaaaaa")
        rows = [x for x in out.splitlines() if x.startswith("| ") and "Commit" not in x]
        self.assertEqual(rows, ["| cccccccccccc | unknown | 0 of 10 | not judged |",  # no start recorded: first
                                "| bbbbbbbbbbbb | 2027-01-02T10:00:00Z | 10 of 10 | met |",
                                "| aaaaaaaaaaaa (reported here) | 2027-01-03T10:00:00Z | 10 of 10 | not met |"])

    def test_the_attempts_say_which_folder_they_cover(self):
        os.makedirs(os.path.join(self.base, "aaaaaaaaaaaa"))
        self.assertIn("recorded in the default evidence folder", sf.attempts(self.base, "aaaaaaaaaaaa", "default"))
        other = sf.attempts(self.base, "aaaaaaaaaaaa", "FAILOVER_EVIDENCE")
        self.assertIn("set by FAILOVER_EVIDENCE", other)
        self.assertIn("anywhere else, are not listed", other)
        # A test folder's list is not titled as the measurement's; the default folder's is.
        self.assertEqual(other.splitlines()[0], "# Every attempt in a folder for the runner's tests (not a measurement)")
        self.assertEqual(sf.attempts(self.base, "aaaaaaaaaaaa", "default").splitlines()[0],
                         "# Every attempt at the failover measurement")
        self.assertIn("is not known", sf.attempts(self.base, "aaaaaaaaaaaa"))


class Drawable(unittest.TestCase):
    """What the charts may be drawn from (summarize_failover.drawable)."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.base = self.tmp.name

    def tearDown(self):
        self.tmp.cleanup()

    def summary(self):
        s = sf.summarize(self.base)
        with open(os.path.join(self.base, "summary.json"), "w") as f:
            json.dump(s, f)
        return s

    def full(self):
        for n in range(1, sf.RUNS + 1):
            write_run(self.base, n)
        return self.summary()

    def change_report(self, run, change):
        path = os.path.join(self.base, f"run{run}", sf.REPORT)
        with open(path) as f:
            rep = json.load(f)
        change(rep)
        with open(path, "w") as f:
            json.dump(rep, f)

    def test_a_full_summary_is_drawable(self):
        self.full()
        s, rep, ops = sf.drawable(self.base)
        self.assertEqual((s["drawn"], rep["Lagging"], len(ops)), (5, 3, 1))

    def test_a_summary_not_in_full_is_not_drawn(self):
        for n in range(1, sf.RUNS):
            write_run(self.base, n)
        self.summary()
        with self.assertRaisesRegex(ValueError, "does not report in full"):
            sf.drawable(self.base)

    def test_a_summary_that_no_longer_matches_the_runs_is_not_drawn(self):
        self.full()
        write_run(self.base, 7, first=650.0)  # a run changed after the summary: a new median
        with self.assertRaisesRegex(ValueError, "summary.json does not match the runs"):
            sf.drawable(self.base)

    def test_a_drawn_run_without_a_snapshot_install_is_not_drawn(self):
        s = self.full()
        self.change_report(s["drawn"], lambda r: r["CatchUp"].update(Installs=[]))
        with self.assertRaisesRegex(ValueError, "no snapshot catch-up to draw"):
            sf.drawable(self.base)

    def test_a_drawn_run_whose_follower_never_answered_is_not_drawn(self):
        # The failure test leaves the answer's time unset, the zero time, if the follower
        # never answered: far below zero in milliseconds from the kill.
        s = self.full()
        self.change_report(s["drawn"], lambda r: r["CatchUp"].update(AnsweredMs=-6.4e13))
        with self.assertRaisesRegex(ValueError, "no snapshot catch-up to draw"):
            sf.drawable(self.base)

    def test_a_drawn_run_without_the_sending_time_is_not_drawn(self):
        s = self.full()
        self.change_report(s["drawn"], lambda r: r["CatchUp"].pop("SentMs"))
        with self.assertRaisesRegex(ValueError, "no snapshot catch-up to draw"):
            sf.drawable(self.base)

    def test_a_drawn_run_whose_write_was_sent_before_its_install_is_not_drawn(self):
        s = self.full()
        self.change_report(s["drawn"], lambda r: r["CatchUp"].update(SentMs=r["CatchUp"]["Installs"][0]["AtMs"] - 1))
        with self.assertRaisesRegex(ValueError, "no snapshot catch-up to draw"):
            sf.drawable(self.base)

    def test_a_drawn_run_whose_write_was_sent_within_the_test_s_wait_is_not_drawn(self):
        # The test waits 500 ms after it sees the install: a write sent sooner was not the
        # one it sent after that wait.
        s = self.full()
        self.change_report(s["drawn"], lambda r: r["CatchUp"].update(SentMs=r["CatchUp"]["Installs"][0]["AtMs"] + 499))
        with self.assertRaisesRegex(ValueError, "no snapshot catch-up to draw"):
            sf.drawable(self.base)

    def test_a_drawn_run_whose_install_came_before_its_restart_is_not_drawn(self):
        s = self.full()
        self.change_report(s["drawn"], lambda r: r["CatchUp"]["Installs"].insert(0, {"AtMs": -3100.0, "Index": 300}))
        with self.assertRaisesRegex(ValueError, "no snapshot catch-up to draw"):
            sf.drawable(self.base)

    def test_a_drawn_run_with_a_malformed_catch_up_is_not_drawn(self):
        s = self.full()
        for bad in ({"Installs": [{"AtMs": "late", "Index": 7}]}, {"Installs": [{"Index": 7}]}, {"Installs": None}):
            self.change_report(s["drawn"], lambda r: r["CatchUp"].update(bad))
            with self.assertRaisesRegex(ValueError, "no snapshot catch-up to draw"):
                sf.drawable(self.base)
        self.change_report(s["drawn"], lambda r: r.update(CatchUp="none"))
        with self.assertRaisesRegex(ValueError, "no snapshot catch-up to draw"):
            sf.drawable(self.base)

    def test_a_drawn_run_without_calls_is_not_drawn(self):
        s = self.full()
        with open(os.path.join(self.base, f"run{s['drawn']}", sf.OPS), "w") as f:
            f.write("client,kind,key,start_ms,end_ms,outcome,code\n")
        with self.assertRaisesRegex(ValueError, "the drawn run has no calls"):
            sf.drawable(self.base)


if __name__ == "__main__":
    unittest.main()
