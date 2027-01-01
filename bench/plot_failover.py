"""Draw the Phase 1 failover timeline from the saved failover results.

    python3 bench/summarize_failover.py bench/results/phase1-failover && python3 bench/plot_failover.py

Writes two charts from bench/results/phase1-failover, both of the run that summary.json
names as drawn (the median time to writable again):
- phase1-failover-timeline.png: each call a bar from its start to its end, one row per
  client, coloured by what the client learned;
- phase1-snapshot-catch-up.png: the stopped follower's restart, each snapshot it
  installed, and its first answered write (it answers only once caught up), over the
  writes the group answered meanwhile. Every number comes from the saved run files. It draws nothing unless the summary
reports in full (every run counts, one commit, one machine) and the drawn run counts.
"""

from __future__ import annotations

import csv
import json
import os
import sys
import textwrap

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt  # noqa: E402
from matplotlib.patches import Patch  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import summarize_failover as sf  # noqa: E402

RESULTS = os.path.join(HERE, "results", "phase1-failover")
CHARTS = os.path.join(HERE, "charts")
# The first two categorical slots of the validated default palette (as bench/plot_phase1.py),
# and a neutral grey for the third; the legend names each, so colour is never alone.
BLUE, ORANGE, GREY = "#257de0", "#f47230", "#9a9a9a"
TEXT, MUTED, GRID = "#191919", "#666666", "#e6e6e6"
OUTCOMES = {"1": ("answered with a result", BLUE), "2": ("outcome unknown (timed out, replica gone, leader changed)", ORANGE),
            "3": ("refused", GREY)}
BEFORE_MS = 2000  # how much of the run before the kill is drawn

plt.rcParams.update({
    "font.size": 10, "text.color": TEXT, "axes.labelcolor": TEXT, "axes.edgecolor": MUTED,
    "xtick.color": MUTED, "ytick.color": MUTED, "axes.spines.top": False, "axes.spines.right": False,
    "axes.grid": True, "grid.color": GRID, "grid.linewidth": 0.8, "figure.facecolor": "white",
    "axes.facecolor": "white", "savefig.facecolor": "white",
})


def load(results: str):
    """The summary and the drawn run's report and calls; raises ValueError if it must not be drawn."""
    with open(os.path.join(results, "summary.json"), encoding="utf-8") as f:
        s = json.load(f)
    if s.get("problems") or s.get("target_met") is None or "drawn" not in s:
        raise ValueError(f"the summary does not report in full: {s.get('problems')}")
    run_dir = os.path.join(results, f"run{s['drawn']}")
    p = sf.problems(run_dir)
    if p:
        raise ValueError(f"the drawn run does not count: {p}")
    with open(os.path.join(run_dir, sf.REPORT), encoding="utf-8") as f:
        rep = json.load(f)
    with open(os.path.join(run_dir, sf.OPS), encoding="utf-8", newline="") as f:
        ops = list(csv.DictReader(f))
    if not ops:
        raise ValueError("the drawn run has no calls")
    cu = rep.get("CatchUp")
    if not isinstance(cu, dict) or not cu.get("Installs") or not cu.get("AnsweredMs", 0) > cu.get("RestartedMs", 0):
        raise ValueError(f"the drawn run has no snapshot catch-up to draw: {cu!r}")
    return s, rep, ops


def timeline(s, rep, ops):
    clients = sorted({int(o["client"]) for o in ops})
    end = max(float(o["end_ms"]) for o in ops)
    fig, ax = plt.subplots(figsize=(10, 1.2 + 0.55 * len(clients) + 1.6))
    fig.subplots_adjust(left=0.09, right=0.98, top=0.8, bottom=0.42)
    for o in ops:
        start, stop = float(o["start_ms"]), float(o["end_ms"])
        if stop < -BEFORE_MS:
            continue
        label, color = OUTCOMES[o["outcome"]]
        row = clients.index(int(o["client"]))
        ax.broken_barh([(max(start, -BEFORE_MS), max(stop - max(start, -BEFORE_MS), 1.0))], (row - 0.32, 0.64),
                       facecolors=color, edgecolor="white", linewidth=0.3)
    marks = (("leader killed", 0.0), ("new leader's line", rep["ElectionMs"]),
             ("first write answered", rep["FirstAnsweredMs"]))
    for i, (label, at) in enumerate(marks):
        ax.axvline(at, color=TEXT, linewidth=1, linestyle=(0, (4, 3)) if i else "-")
        ax.annotate(f"{label}\n{at / 1000:.2f} s", (at, len(clients) - 0.4), xytext=(4, 0), textcoords="offset points",
                    va="bottom", fontsize=8, color=TEXT)
    ax.set_yticks(range(len(clients)), [f"client {c}" for c in clients])
    ax.set_ylim(-0.6, len(clients) + 0.6)
    ax.set_xlim(-BEFORE_MS, end)
    ax.set_xlabel("ms from the kill")
    ax.grid(axis="y", visible=False)
    ax.legend(handles=[Patch(facecolor=c, label=l) for l, c in OUTCOMES.values()], frameon=False, fontsize=8,
              loc="upper left", bbox_to_anchor=(0, -0.28), ncol=3)
    fig.suptitle("Phase 1: the leader killed under load, and the group writable again", x=0.01, ha="left", fontsize=12)
    m = s["median"]
    fig.text(0.01, 0.01, textwrap.fill(
        f"Run {s['drawn']} of {sf.RUNS}, the one with the median time to writable again. Each bar is one call (assign, "
        f"complete or update), from its start to its end. A try that is not answered in 300 ms is given up and sent to "
        f"another replica. The replicas run at production's timing: a {s['tick']} tick and {s['election_ticks']} ticks. "
        f"Over all {sf.RUNS} runs, the median time to writable again was {m['FirstAnsweredMs'] / 1000:.2f} s "
        f"(the longest {s['max']['FirstAnsweredMs'] / 1000:.2f} s), and every client could write again after "
        f"{m['UnavailableMs'] / 1000:.2f} s at the median; target: within {s['target_ms'] / 1000:g} s. "
        f"Where it ran: {s['machine']}, over 127.0.0.1. Commit: {s['commit'][:12]}.", 150),
        ha="left", va="bottom", fontsize=8, color=MUTED)
    return fig


def catch_up(s, rep, ops):
    cu = rep["CatchUp"]
    t0 = cu["RestartedMs"]
    answered = sorted(float(o["end_ms"]) - t0 for o in ops if o["outcome"] == "1" and float(o["end_ms"]) >= t0)
    end = cu["AnsweredMs"] - t0 + 500
    answered = [a for a in answered if a <= end]
    fig, ax = plt.subplots(figsize=(10, 4.6))
    fig.subplots_adjust(left=0.09, right=0.98, top=0.86, bottom=0.3)
    ax.step([0.0] + answered, range(len(answered) + 1), where="post", color=BLUE, linewidth=2,
            label="writes the group answered since the restart")
    ax.annotate("writes the group answered\nsince the restart", (answered[-1] if answered else 0, len(answered)),
                xytext=(-6, 6), textcoords="offset points", ha="right", va="bottom", fontsize=8, color=TEXT)
    top = max(len(answered), 1)
    marks = [("restarted", 0.0)] + [(f"installed a snapshot\nat index {i['Index']:,}", i["AtMs"] - t0) for i in cu["Installs"]] \
        + [("answered its first write:\ncaught up", cu["AnsweredMs"] - t0)]
    for k, (label, at) in enumerate(marks):
        ax.axvline(at, color=ORANGE if 0 < k < len(marks) - 1 else TEXT, linewidth=1.5 if 0 < k < len(marks) - 1 else 1,
                   linestyle="-" if k == 0 else (0, (4, 3)))
        ax.annotate(f"{label}\n{at / 1000:.2f} s", (at, top * (0.95 - 0.22 * (k % 3))), xytext=(4, 0),
                    textcoords="offset points", va="top", fontsize=8, color=TEXT)
    ax.set_xlim(-200, end)
    ax.set_ylim(0, top * 1.08)
    ax.set_xlabel("ms from the lagging replica's restart")
    ax.set_ylabel("writes answered")
    fig.suptitle(f"Phase 1: a stopped follower catches up from a snapshot (replica {rep['Lagging']})", x=0.01,
                 ha="left", fontsize=12)
    n = len(cu["Installs"])
    fig.text(0.01, 0.01, textwrap.fill(
        f"Run {s['drawn']} of {sf.RUNS} (the one drawn in the failover timeline). The follower was stopped while the "
        f"load ran and the leader compacted its log (a snapshot every 20 entries, 100 kept), so on its restart it had "
        f"to install {'a snapshot' if n == 1 else f'{n} snapshots'} rather than take the entries it missed. It answers "
        f"a write only once it has applied that write's entry and every one before it, on its own state. The leader "
        f"was killed {-t0 / 1000:.2f} s after the restart. Production's timing: a {s['tick']} tick, {s['election_ticks']} "
        f"ticks. Where it ran: {s['machine']}, over 127.0.0.1. Commit: {s['commit'][:12]}.", 150),
        ha="left", va="bottom", fontsize=8, color=MUTED)
    return fig


def main() -> int:
    try:
        s, rep, ops = load(RESULTS)
    except (OSError, ValueError) as e:
        print(f"plot_failover.py: not drawn: {e}", file=sys.stderr)
        return 1
    os.makedirs(CHARTS, exist_ok=True)
    for name, draw in (("phase1-failover-timeline.png", timeline), ("phase1-snapshot-catch-up.png", catch_up)):
        path = os.path.join(CHARTS, name)
        draw(s, rep, ops).savefig(path, dpi=120)
        print(f"wrote {os.path.relpath(path, os.path.dirname(HERE))}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
