"""Tests of tools/e2e_check.py, on made-up results: each check has a result it must refuse.

    python3 -m unittest discover -v -s tools -p "test_e2e_check.py"
"""

import json
import os
import subprocess
import sys
import tempfile
import unittest

import e2e_check as e

COMMIT = "0123456789abcdef0123456789abcdef01234567"


def good():
    """A result with every field the checks read, as a run that counts writes it."""
    return {
        "config": {"duration": "15s", "warmup": "5s", "assign_rate_per_sec": 50, "vehicles": 200,
                   "max_in_flight": 64, "arrivals": "even", "seed": 1},
        "valid": True,
        "invalid_because": [],
        "git_commit": COMMIT,
        "server": {
            "info": {"server": "assignd", "git_commit": COMMIT, "faults": "none (built without faultinject)",
                     "tick": "40ms", "election_ticks": "50"},
            "call_times": {"Assign": {"count": 500, "mean_ms": 4.3}, "Complete": {"count": 500, "mean_ms": 4.2}},
            "histograms": {e.COMMIT_HISTOGRAM: {"count": 1520}},
            "gauges": {e.LEADER: {"start": 1, "end": 1}, e.TERM: {"start": 2, "end": 2}},
            "raft_checks": "done",
        },
        "assign": {"rates": {"scheduled_per_sec": 50, "achieved_per_sec": 50, "achieved_share": 1, "valid": True},
                   "latency_from_scheduled": {"count": 500}, "errors": {}, "censored": 0, "unfinished": 0,
                   "unsent_at_end": 0},
        "rides": {"vehicles": 200, "assigns_sent": 750, "completed": 750, "assigns_not_sent_no_free_vehicle": 0,
                  "failures": {}, "vehicles_free_at_end": 200},
    }


class Checks(unittest.TestCase):
    def refused(self, change, want):
        d = good()
        change(d)
        found = e.problems(d, COMMIT)
        self.assertTrue(any(want in p for p in found), f"want a problem with {want!r}, got {found}")

    def test_a_good_run_passes(self):
        self.assertEqual(e.problems(good(), COMMIT), [])

    def test_another_commit_is_refused(self):
        found = e.problems(good(), "f" * 40)
        self.assertTrue(any("not 'ffff" in p for p in found), f"want a problem with another commit, got {found}")

    def test_a_dirty_build_is_refused(self):
        def f(d):
            d["git_commit"] = COMMIT + "-dirty"
        self.refused(f, "not a clean commit")

    def test_a_server_with_fault_injection_is_refused(self):
        self.refused(lambda d: d["server"]["info"].update(faults="lockwait"), "fault injection")

    def test_an_invalid_verdict_is_refused(self):
        self.refused(lambda d: d.update(valid=False), "assignload says the run is invalid")

    def test_a_listed_reason_is_refused(self):
        self.refused(lambda d: d.update(invalid_because=["x"]), "lists reasons")

    def test_another_run_is_refused(self):
        for field, value in (("duration", "16s"), ("warmup", "4s"), ("assign_rate_per_sec", 49), ("vehicles", 100),
                             ("max_in_flight", 65), ("arrivals", "poisson"), ("seed", 2)):
            with self.subTest(field):
                self.refused(lambda d, f=field, v=value: d["config"].update({f: v}), f"the run's {field}")

    def test_a_missing_config_field_is_refused(self):
        self.refused(lambda d: d["config"].pop("seed"), "the run's seed is None")

    def test_production_timing_is_refused(self):
        self.refused(lambda d: d["server"]["info"].update(tick="100ms"), "the server's tick")
        self.refused(lambda d: d["server"]["info"].update(election_ticks="10"), "the server's election_ticks")

    def test_an_election_check_not_done_is_refused(self):
        for state in ("not served", "incomplete", None):
            with self.subTest(state):
                self.refused(lambda d, s=state: d["server"].update(raft_checks=s), "the election check's state")

    def test_a_leadership_lost_is_refused(self):
        self.refused(lambda d: d["server"]["gauges"].update({e.LEADER: {"start": 1, "end": 0}}), "did not lead")

    def test_a_term_change_or_none_is_refused(self):
        self.refused(lambda d: d["server"]["gauges"].update({e.TERM: {"start": 2, "end": 3}}), "the Raft term changed")
        self.refused(lambda d: d["server"]["gauges"].pop(e.TERM), "the Raft term changed")

    def test_no_assign_times_from_the_server_is_refused(self):
        self.refused(lambda d: d["server"]["call_times"].pop("Assign"), "no Assign times")
        self.refused(lambda d: d["server"]["call_times"]["Assign"].update(count=0), "no Assign times")

    def test_no_commit_times_is_refused(self):
        self.refused(lambda d: d["server"]["histograms"].pop(e.COMMIT_HISTOGRAM), "no commit times")

    def test_too_little_sent_is_refused(self):
        self.refused(lambda d: d["assign"]["rates"].update(achieved_share=0.98), "under 99%")
        self.refused(lambda d: d["assign"]["rates"].update(valid=False), "under 99%")
        self.refused(lambda d: d["assign"].pop("rates"), "not recorded")

    def test_no_assign_measured_is_refused(self):
        self.refused(lambda d: d["assign"]["latency_from_scheduled"].update(count=0), "no assign was measured")

    def test_errors_are_refused(self):
        self.refused(lambda d: d["assign"]["errors"].update(Unavailable=1), "answered with an error")
        self.refused(lambda d: d["assign"].pop("errors"), "answered with an error")

    def test_censored_unfinished_or_unsent_are_refused(self):
        for field in ("censored", "unfinished", "unsent_at_end"):
            with self.subTest(field):
                self.refused(lambda d, f=field: d["assign"].update({f: 1}), f"the assigns' {field}")
                self.refused(lambda d, f=field: d["assign"].pop(f), f"the assigns' {field}")

    def test_rides_not_completed_are_refused(self):
        self.refused(lambda d: d["rides"].update(completed=749), "rides completed")
        self.refused(lambda d: d["rides"].update(assigns_sent=0, completed=0), "rides completed")

    def test_no_free_vehicle_is_refused(self):
        self.refused(lambda d: d["rides"].update(assigns_not_sent_no_free_vehicle=1), "no free vehicle")

    def test_ride_failures_are_refused(self):
        self.refused(lambda d: d["rides"].update(failures={"Complete": 1}), "rides failed")

    def test_ride_failures_not_recorded_are_refused(self):
        self.refused(lambda d: d["rides"].pop("failures"), "rides failed: not recorded")

    def test_no_free_vehicle_not_recorded_is_refused(self):
        self.refused(lambda d: d["rides"].pop("assigns_not_sent_no_free_vehicle"), "no free vehicle: not recorded")

    def test_a_term_written_as_null_is_refused(self):
        self.refused(lambda d: d["server"]["gauges"].update({e.TERM: {"start": None, "end": None}}), "the Raft term changed, or was not read")

    def test_a_count_written_as_null_is_refused_without_an_error(self):
        self.refused(lambda d: d["server"]["call_times"]["Assign"].update(count=None), "no Assign times")
        self.refused(lambda d: d["assign"]["latency_from_scheduled"].update(count=None), "no assign was measured")
        self.refused(lambda d: d["rides"].update(assigns_sent=None), "rides completed")
        self.refused(lambda d: d["assign"]["rates"].update(achieved_share=None), "the generator sent under")

    def test_a_part_written_as_null_is_refused_without_an_error(self):
        self.refused(lambda d: d.update(server=None), "the server's info is not recorded")
        self.refused(lambda d: d["server"].update(call_times=None), "no Assign times")
        self.refused(lambda d: d["server"]["gauges"].update({e.TERM: None}), "the Raft term changed, or was not read")
        self.refused(lambda d: d["assign"].update(latency_from_scheduled=None), "no assign was measured")
        self.refused(lambda d: d["assign"].update(rates=None), "the generator sent under")
        self.refused(lambda d: d.update(rides=None), "rides completed")
        self.refused(lambda d: d["rides"].update(vehicles=None, vehicles_free_at_end=None), "vehicles free at the end")

    def test_a_part_written_as_another_type_is_refused_without_an_error(self):
        self.refused(lambda d: d["server"].update(call_times=[]), "no Assign times")
        self.refused(lambda d: d.update(rides="none"), "rides completed")

    def test_too_few_server_assign_times_are_refused(self):
        self.refused(lambda d: d["server"]["call_times"]["Assign"].update(count=494), "under 99% of the 500 assigns measured")

    def test_server_assign_times_of_zero_are_refused(self):
        self.refused(lambda d: d["server"]["call_times"]["Assign"].update(mean_ms=0), "not above 0")

    def test_a_commit_count_of_zero_is_refused(self):
        self.refused(lambda d: d["server"]["histograms"][e.COMMIT_HISTOGRAM].update(count=0), "no commit times")

    def test_vehicles_left_busy_are_refused(self):
        self.refused(lambda d: d["rides"].update(vehicles_free_at_end=199), "vehicles free at the end")
        self.refused(lambda d: d["rides"].pop("vehicles"), "vehicles free at the end")

    def test_every_problem_is_listed(self):
        d = good()
        d["valid"] = False
        d["server"]["raft_checks"] = "incomplete"
        d["rides"]["failures"] = {"Complete": 1}
        self.assertGreaterEqual(len(e.problems(d, COMMIT)), 3)

    def test_the_command_exits_1_on_a_problem_and_0_on_none(self):
        script = os.path.join(os.path.dirname(os.path.abspath(__file__)), "e2e_check.py")
        with tempfile.TemporaryDirectory() as tmp:
            path = os.path.join(tmp, "r.json")
            for d, want in ((good(), 0), (dict(good(), valid=False), 1)):
                with open(path, "w", encoding="utf-8") as f:
                    json.dump(d, f)
                r = subprocess.run([sys.executable, script, path, COMMIT], capture_output=True, text=True)
                self.assertEqual(r.returncode, want, r.stderr)
            r = subprocess.run([sys.executable, script, os.path.join(tmp, "none.json"), COMMIT], capture_output=True, text=True)
            self.assertEqual(r.returncode, 1)
            self.assertIn("no readable result", r.stderr)
            self.assertNotIn(tmp, r.stderr)  # no local path in what it prints
            for top in (None, [good()]):
                with open(path, "w", encoding="utf-8") as f:
                    json.dump(top, f)
                r = subprocess.run([sys.executable, script, path, COMMIT], capture_output=True, text=True)
                self.assertEqual(r.returncode, 1)
                self.assertIn("the result is not an object", r.stderr)


if __name__ == "__main__":
    unittest.main()
