"""Draw the Phase 0 charts from the saved results.

    python bench/summarize.py && python bench/plot.py

Writes bench/charts/phase0-latency-by-k.png and phase0-schedule-vs-achieved.png. Every
number comes from bench/results/phase0: summary.json for the medians, and the run files
for the per-second counts.
"""

import glob
import json
import math
import os
import textwrap

import sys

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt  # noqa: E402
import matplotlib.ticker  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))
RESULTS = os.path.join(HERE, "results", "phase0")
CHARTS = os.path.join(HERE, "charts")
sys.path.insert(0, HERE)
from runcheck import seconds  # noqa: E402

# The first three categorical slots of the validated default palette, light surface.
BLUE, ORANGE, AQUA = "#257de0", "#f47230", "#00b894"
TEXT, MUTED, GRID = "#191919", "#666666", "#e6e6e6"

plt.rcParams.update({
    "font.size": 10, "text.color": TEXT, "axes.labelcolor": TEXT, "axes.edgecolor": MUTED,
    "xtick.color": MUTED, "ytick.color": MUTED, "axes.spines.top": False, "axes.spines.right": False,
    "axes.grid": True, "grid.color": GRID, "grid.linewidth": 0.8, "figure.facecolor": "white",
    "axes.facecolor": "white", "savefig.facecolor": "white",
})


def caption(fig, text, width=150):
    fig.text(0.01, 0.01, textwrap.fill(text, width), ha="left", va="bottom", fontsize=8, color=MUTED)


def latency_by_k(summary):
    names = [n for n in ("k1", "k5", "k10", "k50") if n in summary["rows"]]
    rows = [summary["rows"][n] for n in names]
    empty = [n for n in names if not summary["rows"][n]["valid_runs"]]
    if empty:
        raise SystemExit(f"plot.py: no valid run in {', '.join(empty)}; nothing honest to draw")
    fig, ax = plt.subplots(figsize=(7.5, 4.6))
    fig.subplots_adjust(left=0.1, right=0.97, top=0.84, bottom=0.27)
    width = 0.26
    series = (("query_client_p50", "p50", BLUE), ("query_client_p99", "p99", ORANGE),
              ("query_client_p99_9", "p99.9", AQUA))
    for i, (key, label, color) in enumerate(series):
        xs = [j + (i - 1) * width for j in range(len(rows))]
        ys = [r[key] for r in rows]
        # A white edge leaves a gap between neighbouring bars.
        ax.bar(xs, ys, width=width, color=color, edgecolor="white", linewidth=2, label=label, zorder=2)
        for x, y, n in zip(xs, ys, names):
            if n == "k10":  # values on the headline setting only
                ax.annotate(f"{y:.2f}", (x, y), xytext=(0, 3), textcoords="offset points",
                            ha="center", va="bottom", fontsize=8, color=TEXT)
    ax.set_xticks(range(len(rows)), [f"k = {r['config']['k']}" for r in rows])
    ax.grid(axis="x", visible=False)
    ax.set_axisbelow(True)
    ax.set_ylim(0, 1.25 * max(r["query_client_p99_9"] for r in rows))  # room for the legend
    ax.set_ylabel("FindNearest latency (ms)")
    ax.legend(loc="upper left", frameon=False, ncol=3)
    r = rows[0]
    c = r["config"]
    fig.suptitle("Nearest-k query latency by k", x=0.1, ha="left", fontsize=12, color=TEXT)
    ax.set_title(f"{c['query_rate_per_sec']:,} queries/s with {c['update_rate_per_sec']:,} updates/s; "
                 "median of the valid runs; values shown at k = 10", loc="left", fontsize=9, color=MUTED)
    valid = ", ".join(f"k = {x['config']['k']}: {x['valid_runs']} of {x['runs']}" for x in rows)
    commits = sorted({h[:7] for x in rows for h in x["commits"]})
    caption(fig, f"Latency from each request's scheduled time (open loop), measured by cmd/loadgen; the targets are "
                 f"a p99 under 20 ms and a p99.9 under 50 ms. One indexd on CPUs {r['server_cpus']}, resolution "
                 f"{r['resolution']}; generator on CPUs {r['generator_cpus']}; updates in batches of {r['batch']}; "
                 f"{seconds(c['duration']) - seconds(c['warmup']):.0f} s measured after a "
                 f"{seconds(c['warmup']):.0f} s warm-up. A run is valid if it sent at least 99% of its schedule, "
                 f"every measured request was answered, and no update was rejected (valid: {valid}). Commits "
                 f"{', '.join(commits)}. Drawn by bench/plot.py from bench/results/phase0/summary.json, which "
                 f"bench/summarize.py makes from the run files.", width=125)
    fig.savefig(os.path.join(CHARTS, "phase0-latency-by-k.png"), dpi=110)
    plt.close(fig)


def runs_of(setting):
    out = []
    for path in sorted(glob.glob(os.path.join(RESULTS, setting, "run*.json"))):
        with open(path, encoding="utf-8") as f:
            d = json.load(f)
        d["_run"] = os.path.basename(path)[3:-5]
        out.append(d)
    return out


def shown_run(setting, kept):
    """The run a panel draws: for a step that kept up, its valid run with the lowest share
    sent; for one that did not, its invalid run with the lowest share sent."""
    runs = [d for d in runs_of(setting) if d["valid"] == kept]
    return min(runs, key=lambda d: d["streams"]["UpdateLocations"]["rates"]["achieved_share"])


def schedule_vs_achieved(summary):
    steps = sorted((n for n in summary["rows"] if n.startswith("updates-")), key=lambda n: int(n.split("-")[1]))
    kept = [n for n in steps if summary["rows"][n]["valid_runs"] >= 2]
    lost = [n for n in steps if summary["rows"][n]["valid_runs"] < 2]
    panels = ([(kept[-1], True)] if kept else []) + ([(lost[0], False)] if lost else [])
    if not panels:
        return
    fig, axes = plt.subplots(1, len(panels), figsize=(5.2 * len(panels), 4.4), sharey=False, squeeze=False)
    fig.subplots_adjust(left=0.08, right=0.98, top=0.78, bottom=0.27, wspace=0.25)
    for ax, (name, was_kept) in zip(axes[0], panels):
        d = shown_run(name, was_kept)
        s = d["streams"]["UpdateLocations"]
        batch = d["config"]["batch_size"]
        xs = range(len(s["scheduled_per_second"]))
        drawn = []
        # Answered OK at the back, the schedule dashed on top, so that each line stays visible.
        for key, label, color, style in (("ok_replies_per_second", "answered OK", AQUA, "-"),
                                         ("sent_per_second", "sent", ORANGE, "-"),
                                         ("scheduled_per_second", "due", BLUE, "--")):
            ys = [v * batch for v in s[key]]
            ax.plot(list(xs), ys, color=color, linewidth=2, linestyle=style, label=label)
            drawn.extend(ys)
        # The axis is zoomed to the data, so that a shortfall of 1% shows; no point is cut off.
        rate = d["config"]["update_rate_per_sec"]
        low, high = min(drawn + [rate]), max(drawn + [rate])
        pad = max(0.02 * rate, 0.05 * (high - low))
        ax.set_ylim(low - pad, high + pad)
        warmup = seconds(d["config"]["warmup"])
        ax.axvline(warmup, color=MUTED, linewidth=1, linestyle=":")
        ax.text(warmup + 0.5, low - pad / 2, "warm-up ends", color=MUTED, fontsize=8, va="center")
        ax.set_xlabel("second of the run")
        ax.set_ylabel("updates per second (axis not from 0)")
        verdict = "valid" if d["valid"] else "invalid"
        share = math.floor(10000 * s["rates"]["achieved_share"]) / 100
        ax.set_title(f"{rate:,.0f} updates/s asked\nrun {d['_run']}: {share:.2f}% sent in the measured window, {verdict}",
                     loc="left", fontsize=9, color=MUTED)
        ax.yaxis.set_major_formatter(matplotlib.ticker.FuncFormatter(lambda v, _: f"{v / 1e6:.2f}M"))
    axes[0][0].legend(loc="lower right", frameon=False)
    fig.suptitle("Load-generator schedule vs achieved rate (UpdateLocations)", x=0.08, ha="left",
                 fontsize=12, color=TEXT)
    c = shown_run(*panels[0])["config"]
    which = {True: "the highest step where most runs were valid, its valid run with the lowest share sent",
             False: "the first step where most were not, its invalid run with the lowest share sent"}
    sides = ["Left", "right"] if len(panels) == 2 else ["Shown"]
    described = "; ".join(f"{side}: {which[k]}" for side, (_, k) in zip(sides, panels))
    if len(panels) == 1 and panels[0][1]:
        described += ". No step failed"
    caption(fig, f"Per-second counts saved by cmd/loadgen: updates due by the schedule, sent, and answered OK, "
                 f"in batches of {c['batch_size']} updates, with {c['query_rate_per_sec']:,} queries/s (k = {c['k']}) "
                 f"alongside; where the lines coincide, the dashed schedule lies on top, and sent hides answered OK. "
                 f"{described}. A run is valid only if it sends at least 99% of its schedule. The vertical axis "
                 f"does not start at zero. Drawn by bench/plot.py from the run files in bench/results/phase0.",
            width=170)
    fig.savefig(os.path.join(CHARTS, "phase0-schedule-vs-achieved.png"), dpi=110)
    plt.close(fig)


def main():
    os.makedirs(CHARTS, exist_ok=True)
    with open(os.path.join(RESULTS, "summary.json"), encoding="utf-8") as f:
        summary = json.load(f)
    latency_by_k(summary)
    schedule_vs_achieved(summary)
    print("charts in", os.path.relpath(CHARTS))


if __name__ == "__main__":
    main()
