"""Draw the Phase 1 failover timeline from the saved failover results.

    python3 bench/summarize_failover.py bench/results/phase1-failover && python3 bench/plot_failover.py

Writes two charts from bench/results/phase1-failover, both of the run that summary.json
names as drawn (the lower of the two middle runs by time to writable again):
- phase1-failover-timeline.png: each call a bar from its start to its end, one row per
  client, coloured by what the client learned;
- phase1-snapshot-catch-up.png: the stopped follower's restart, each snapshot it
  installed, when the test sent it its first write and when that write was answered
  (which it is only once the follower has caught up), over the writes the group answered
  meanwhile.
Every measured number and setting in them comes from the saved run files. It draws
nothing that summarize_failover.drawable() refuses: a summary that does not report in
full (every run counts, one commit, one machine) or no longer matches the runs.
"""

from __future__ import annotations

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
    # One line per label, each a step higher than the one before: the first write is often
    # answered within tens of ms of the new leader's line, so labels side by side collide;
    # and a dash of its own for each line, which can be drawn almost on top of each other.
    for i, (label, at) in enumerate(marks):
        ax.axvline(at, color=TEXT, linewidth=1, linestyle=("-", (0, (1, 2)), (0, (4, 3)))[i])
        ax.annotate(f"{label} {at / 1000:.2f} s", (at, len(clients) - 0.45 + 0.45 * i), xytext=(4, 0),
                    textcoords="offset points", va="bottom", fontsize=8, color=TEXT)
    ax.set_yticks(range(len(clients)), [f"client {c}" for c in clients])
    ax.set_ylim(-0.6, len(clients) + 1.0)
    ax.set_xlim(-BEFORE_MS, end)
    ax.set_xlabel("ms from the kill")
    ax.grid(axis="y", visible=False)
    ax.legend(handles=[Patch(facecolor=c, label=l) for l, c in OUTCOMES.values()], frameon=False, fontsize=8,
              loc="upper left", bbox_to_anchor=(0, -0.28), ncol=3)
    fig.suptitle("Phase 1: the leader killed under load, and the group writable again", x=0.01, ha="left", fontsize=12)
    m = s["median"]
    fig.text(0.01, 0.01, textwrap.fill(
        f"Run {s['drawn']} of {sf.RUNS}, the lower of the two middle runs by time to writable again. Each bar is one "
        f"try of a call (assign or complete), from its start to its end. A try that is not answered in {rep['TryTimeoutMs']:g} ms "
        f"is given up and sent to another replica. The replicas run at production's timing: a {s['tick']} tick and "
        f"{s['election_ticks']} ticks, with their data on {rep['DataFS']}. "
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
    end = cu["AnsweredMs"] - t0 + 500  # half a second past the answer
    answered = [a for a in answered if a <= end]
    fig, ax = plt.subplots(figsize=(10, 4.6))
    fig.subplots_adjust(left=0.09, right=0.98, top=0.86, bottom=0.3)
    ax.step([0.0] + answered, range(len(answered) + 1), where="post", color=BLUE, linewidth=2,
            label="writes the group answered since the restart")
    top = max(len(answered), 1)
    marks = [("restarted", 0.0)] + [(f"installed a snapshot\nat index {i['Index']:,}", i["AtMs"] - t0) for i in cu["Installs"]] \
        + [("first write sent", cu["SentMs"] - t0), ("first write answered", cu["AnsweredMs"] - t0)]
    for k, (label, at) in enumerate(marks):
        install = 0 < k < len(marks) - 2
        ax.axvline(at, color=ORANGE if install else TEXT, linewidth=1.5 if install else 1,
                   linestyle="-" if k == 0 else (0, (4, 3)))
        # The first write's sending is labelled to the left of its line, since its answer's
        # line comes close after it.
        left = k == len(marks) - 2
        ax.annotate(f"{label}\n{at / 1000:.2f} s", (at, top * (0.95 - 0.22 * (k % 3))), xytext=(-4 if left else 4, 0),
                    textcoords="offset points", ha="right" if left else "left", va="top", fontsize=8, color=TEXT)
    ax.set_xlim(-200, end)
    ax.set_ylim(0, top * 1.08)
    ax.set_xlabel("ms from the lagging replica's restart")
    ax.set_ylabel("writes the group answered\nsince the restart")
    fig.suptitle(f"Phase 1: a stopped follower catches up from a snapshot (replica {rep['Lagging']})", x=0.01,
                 ha="left", fontsize=12)
    n = len(cu["Installs"])
    fig.text(0.01, 0.01, textwrap.fill(
        f"Run {s['drawn']} of {sf.RUNS} (the one drawn in the failover timeline). The follower was stopped while the "
        f"load ran and the leader compacted its log (a snapshot every {rep['SnapshotEvery']} entries, "
        f"{rep['KeepEntries']} kept), so on its restart it installed {'a snapshot' if n == 1 else f'{n} snapshots'} "
        f"before its first answered write, rather than take the entries it missed. It answers a write only once it has "
        f"applied that write's entry and every one before it, on its own state, so the answer marks the latest the "
        f"catch-up can have ended, not when it ended: the test sends that write only some time after it sees the "
        f"install. The leader "
        f"was killed {-t0 / 1000:.2f} s after the restart. Production's timing: a {s['tick']} tick, {s['election_ticks']} "
        f"ticks, data on {rep['DataFS']}. Where it ran: {s['machine']}, over 127.0.0.1. Commit: {s['commit'][:12]}.", 150),
        ha="left", va="bottom", fontsize=8, color=MUTED)
    return fig


def main() -> int:
    try:
        s, rep, ops = sf.drawable(RESULTS)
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
