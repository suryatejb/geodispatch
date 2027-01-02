"""Draw the Phase 1 charts from the saved results.

    python bench/summarize_phase1.py && python bench/plot_phase1.py

Writes bench/charts/phase1-commit-latency.png, phase1-assigns-per-second.png and
phase1-assign-latency.png from bench/results/phase1/summary.json. Every number comes
from that file.
"""

import json
import os
import sys
import textwrap

import matplotlib
import matplotlib.ticker

matplotlib.use("Agg")
import matplotlib.pyplot as plt  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import summarize_phase1 as p1  # noqa: E402

RESULTS = os.path.join(HERE, "results", "phase1")
CHARTS = os.path.join(HERE, "charts")
# The first two categorical slots of the validated default palette, light surface.
BLUE, ORANGE = "#257de0", "#f47230"
TEXT, MUTED, GRID = "#191919", "#666666", "#e6e6e6"
MODES = (("on", "batching on", BLUE, "o"), ("off", "batching off", ORANGE, "s"))

plt.rcParams.update({
    "font.size": 10, "text.color": TEXT, "axes.labelcolor": TEXT, "axes.edgecolor": MUTED,
    "xtick.color": MUTED, "ytick.color": MUTED, "axes.spines.top": False, "axes.spines.right": False,
    "axes.grid": True, "grid.color": GRID, "grid.linewidth": 0.8, "figure.facecolor": "white",
    "axes.facecolor": "white", "savefig.facecolor": "white",
})


# The values a latency axis may be labelled at, in ms (see round_ticks).
NICE_MS = [10, 20, 50, 100, 200, 300, 400, 500, 600, 700, 800, 900, 1000, 1100, 1200, 1300, 1400, 1500,
           1600, 1700, 1800, 1900, 2000, 2500, 3000, 4000, 5000, 7000, 10000, 15000, 20000, 30000, 50000]
SPARSE_MS = [10, 20, 50, 100, 200, 300, 500, 700, 1000, 1500, 2000, 3000, 5000, 7000, 10000, 20000, 30000,
             50000]


def round_ticks(lo, hi):
    """Round values to label a latency axis from lo to hi ms: from NICE_MS over a range of
    less than twice its bottom, else SPARSE_MS; if fewer than two fall in the range, the
    multiples of the smallest step that gives two to six of them."""
    ticks = [v for v in (NICE_MS if hi < 2 * lo else SPARSE_MS) if lo <= v <= hi]
    if len(ticks) >= 2:
        return ticks
    for step in (1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000, 20000, 50000):
        t = [v for v in range(0, int(hi) + 1, step) if v >= lo]
        if 2 <= len(t) <= 6:
            return t
    return ticks


def direct_label(ax, xs, ys, label, other):
    """A series' name beside its last point. A series of one point is named above or under
    it, on the side away from the other series (other: its xs and ys) at that rate, whose
    line on to the next rate would cross a name put to the right."""
    if len(xs) == 1:
        below = dict(zip(*other)).get(xs[0], float("-inf")) > ys[0]
        ax.annotate(label, (xs[0], ys[0]), xytext=(-4, -9 if below else 9), textcoords="offset points",
                    ha="left", va="top" if below else "bottom", fontsize=8, color=TEXT)
    elif xs:
        ax.annotate(label, (xs[-1], ys[-1]), xytext=(6, 0), textcoords="offset points",
                    va="center", fontsize=8, color=TEXT)

def hollow(ax, summary, mode, key, color, marker):
    """Draws hollow the points at which a run's assign p99 was not shown to be under the
    latency limit (over it, or only a lower bound: p1.over_limit())."""
    xs, ys = p1.over_limit(summary, mode, key)
    ax.plot(xs, ys, linestyle="none", marker=marker, markersize=8, markerfacecolor="white",
            markeredgecolor=color, markeredgewidth=2)


def caption(fig, text, width=130, plot_in=2.9, top_in=0.9):
    """Writes the caption under the plots, and sizes the figure so that it never runs into
    the axis labels: the plots keep plot_in inches of height, the title and the legend
    top_in, and the caption as many lines as it wraps to."""
    wrapped = textwrap.fill(text, width)
    caption_in = (wrapped.count("\n") + 1) * 8 * 1.3 / 72 + 0.15
    bottom_in = caption_in + 0.75  # the tick labels and the axis label above the caption
    height = plot_in + top_in + bottom_in
    fig.set_size_inches(fig.get_size_inches()[0], height)
    fig.subplots_adjust(top=1 - top_in / height, bottom=bottom_in / height)
    fig.text(0.01, 0.01, wrapped, ha="left", va="bottom", fontsize=8, color=MUTED)


def legend_above(fig, ax):
    """One legend for both plots, under the title, where no point or direct label is."""
    handles, labels = ax.get_legend_handles_labels()
    fig.legend(handles, labels, frameon=False, fontsize=8, loc="upper left", bbox_to_anchor=(0.01, 0.93), ncol=2)


def commit_latency(summary, machine):
    fig, axes = plt.subplots(1, 2, figsize=(9, 4.4), sharex=True)
    fig.subplots_adjust(left=0.08, right=0.9, wspace=0.45)
    for ax, key, title in ((axes[0], "commit_p50_ms", "p50"), (axes[1], "commit_p99_ms", "p99")):
        for mode, label, color, marker in MODES:
            xs, ys = p1.series(summary, mode, key)
            ax.plot(xs, ys, color=color, linewidth=2, marker=marker, markersize=8,
                    markeredgecolor="white", markeredgewidth=2, label=label)
            direct_label(ax, xs, ys, label, p1.series(summary, "off" if mode == "on" else "on", key))
        ax.set_xscale("log")
        ax.set_xticks(p1.RATES, [f"{r:,}" for r in p1.RATES])
        ax.minorticks_off()
        ax.set_ylim(bottom=0)
        ax.set_title(f"commit latency, {title}", fontsize=10, loc="left")
        ax.set_xlabel("assigns sent per second")
        ax.set_ylabel("ms")
    legend_above(fig, axes[0])
    fig.suptitle("Phase 1: commit latency on the leader, with and without batching", x=0.01, ha="left", fontsize=12)
    lower = sorted({f"{name} {k[len('commit_'):-len('_ms')]}" for name, v in summary["settings"].items()
                    if v.get("reported") for k in v["median"]["lower_bounds"] if k.startswith("commit_")})
    caption(fig, f"Medians of {p1.RUNS} runs per point (a line stops at the first rate where a run did not count), "
            "from the leader's own histogram (bucket estimates), from the end "
            "of the warm-up until after the generator's drain: from the proposal to its result. Each assign "
            "answered OK is followed by its ride's complete, so the group commits about twice the assign rate. "
            + (f"Lower bounds only (past the last bucket): {', '.join(lower)}. " if lower else "")
            + f"{p1.LIMITS} Where they ran: {machine}. Commit: {', '.join(summary['commits'])}.")
    return fig


def assigns_per_second(summary, machine):
    fig, ax = plt.subplots(figsize=(7, 6.2))
    fig.subplots_adjust(left=0.11, right=0.8)
    ax.plot(p1.RATES, p1.RATES, color=MUTED, linewidth=1, linestyle="--")
    ax.annotate("all sent answered", (p1.RATES[-1], p1.RATES[-1]), xytext=(6, 0), textcoords="offset points",
                va="center", fontsize=8, color=MUTED)
    for mode, label, color, marker in MODES:
        xs, ys = p1.series(summary, mode, "ok_assigns_per_sec")
        ax.plot(xs, ys, color=color, linewidth=2, marker=marker, markersize=8, markeredgecolor="white",
                markeredgewidth=2, label=label)
        hollow(ax, summary, mode, "ok_assigns_per_sec", color, marker)
    ax.set_xscale("log")
    ax.set_yscale("log")
    ax.set_xticks(p1.RATES, [f"{r:,}" for r in p1.RATES])
    ax.set_yticks(p1.RATES, [f"{r:,}" for r in p1.RATES])
    ax.minorticks_off()
    ax.set_xlabel("assigns sent per second")
    ax.set_ylabel("assigns answered OK per second")
    ax.legend(frameon=False, fontsize=8, loc="upper left")
    fig.suptitle("Phase 1: assignments per second", x=0.01, ha="left", fontsize=12)
    window = int(p1.DURATION[:-1]) - int(p1.WARMUP[:-1])
    caption(fig, f"Medians of {p1.RUNS} {window} s windows per point; a line stops at the first rate where a run did not "
            "count, and a run counts only if nearly all it sent was answered, so the points sit near the dashed line by "
            "construction. " + p1.throughput_caption(summary) + " The target is 500 per second, with the same limit. "
            f"{p1.LIMITS} Where they ran: {machine}. Commit: {', '.join(summary['commits'])}.", width=100,
            plot_in=3.6, top_in=0.6)
    return fig


def lower_bound_points(summary):
    """The caption's sentence on the points drawn at a lower bound (a median that the
    summary marks "≥"), or nothing if there are none."""
    points = [f"{name} {title}" for name, v in summary["settings"].items() if v.get("reported")
              for key, title in (("assign_p50_ms", "p50"), ("assign_p99_ms", "p99")) if key in v["median"]["lower_bounds"]]
    return ("Drawn at a lower bound (censored assigns, or a reading at the histogram's top): "
            + ", ".join(points) + ". ") if points else ""


def assign_latency(summary, machine):
    limit = summary["latency_p99_limit_ms"]
    fig, axes = plt.subplots(1, 2, figsize=(9, 5.2), sharex=True)
    fig.subplots_adjust(left=0.08, right=0.9, wspace=0.45)
    for ax, key, title in ((axes[0], "assign_p50_ms", "p50"), (axes[1], "assign_p99_ms", "p99")):
        for mode, label, color, marker in MODES:
            xs, ys = p1.series(summary, mode, key)
            ax.plot(xs, ys, color=color, linewidth=2, marker=marker, markersize=8,
                    markeredgecolor="white", markeredgewidth=2, label=label)
            hollow(ax, summary, mode, key, color, marker)
            direct_label(ax, xs, ys, label, p1.series(summary, "off" if mode == "on" else "on", key))
        ax.set_xscale("log")
        ax.set_yscale("log")
        ax.set_xticks(p1.RATES, [f"{r:,}" for r in p1.RATES])
        ax.minorticks_off()
        ax.set_title(f"assign latency, {title}", fontsize=10, loc="left")
        ax.set_xlabel("assigns sent per second")
        ax.set_ylabel("ms")
    axes[1].axhline(limit, color=MUTED, linewidth=1, linestyle="--")
    axes[1].annotate(f"limit, {limit:g} ms (provisional)", (p1.RATES[0], limit), xytext=(0, 4),
                     textcoords="offset points", fontsize=8, color=MUTED)
    # Round values as ticks, from each panel's own range once everything is drawn: a log
    # axis's own ticks, over less than a power of ten, label one value or fall back to
    # evenly spaced ones.
    for ax in axes:
        lo, hi = ax.get_ylim()
        ax.yaxis.set_major_locator(matplotlib.ticker.FixedLocator(round_ticks(lo, hi)))
        ax.yaxis.set_major_formatter(matplotlib.ticker.FuncFormatter(lambda v, _: f"{v:,.0f}"))
        ax.yaxis.set_minor_locator(matplotlib.ticker.NullLocator())
    legend_above(fig, axes[0])
    fig.suptitle("Phase 1: assign latency against the rate sent, with and without batching", x=0.01, ha="left", fontsize=12)
    caption(fig, f"Medians of {p1.RUNS} runs per point, from the generator, from each assign's scheduled send "
            "time to its answer, so a backlog counts (open loop). A line stops at the first rate where a run did "
            "not count; the summary lists those runs with their latency, marked as not counted. Up to there every "
            "setting is drawn, under the limit or not. The throughput figure is the highest rate at which "
            f"every run counts and every run's p99 is under the limit (dashed), {limit:g} ms: a provisional "
            "limit the AI tool proposed, as the outline sets no latency bound for assignments. A point is a median, "
            "so it can sit under the limit while one run was over it: a hollow point is a rate at which a run's p99 "
            "was not shown to be under the limit (over it, or only a lower bound). " + lower_bound_points(summary)
            + f"{p1.LIMITS} Where they ran: {machine}. Commit: {', '.join(summary['commits'])}.")
    return fig


def main():
    with open(os.path.join(RESULTS, "summary.json"), encoding="utf-8") as f:
        summary = json.load(f)
    if not any(s["reported"] for s in summary["settings"].values()):
        raise SystemExit("plot_phase1.py: no setting was reported; nothing honest to draw")
    machine = summary.get("machine", "")
    os.makedirs(CHARTS, exist_ok=True)
    for name, fig in (("phase1-commit-latency.png", commit_latency(summary, machine)),
                      ("phase1-assigns-per-second.png", assigns_per_second(summary, machine)),
                      ("phase1-assign-latency.png", assign_latency(summary, machine))):
        fig.savefig(os.path.join(CHARTS, name), dpi=150)
    return 0


if __name__ == "__main__":
    sys.exit(main())
