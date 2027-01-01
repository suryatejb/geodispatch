# Benchmarks

The Phase 0 baseline: one `indexd` on one machine, driven by the open-loop load generator.

| File | What it is |
|---|---|
| `baseline.sh` | Runs every setting of the baseline, three times each (in WSL or Linux). It is resumable: a run whose result is already saved, from a clean commit with the same code, is skipped |
| `summarize.py` | Reads the result files and writes `results/phase0/summary.md` and `summary.json`: medians of the valid runs, the profiling-overhead check and the lock rule. It refuses a result whose two programs weren't built from one clean commit, or that was built with fault injection |
| `runcheck.py` | The checks a result must pass to count: one clean commit for both programs, no fault injection, and the flags of its setting. Used by `baseline.sh` and `summarize.py` |
| `test_summarize.py` | Tests of the summary's rules on made-up results, run in CI |
| `test_baseline.sh` | Tests of `baseline.sh` with a fake `tools/loadtest.sh`, run in CI |
| `plot.py` | Draws the charts in `charts/` from `summary.json` and the result files |
| `results/phase0/<setting>/run<N>.json` | One file per run, as `cmd/loadgen` wrote it: the settings, the server's own description, rates, latencies, per-second counts |
| `charts/` | The charts, drawn by `plot.py` |

To repeat it:

```sh
bash bench/baseline.sh            # about 75 minutes; or give a setting's name prefix
python bench/summarize.py
python bench/plot.py              # needs matplotlib (requirements.txt)
```

`baseline.sh` needs a clean tree, because Go marks a build from a tree with any
uncommitted or untracked file, and a result must name the commit it came from. While it
runs, the results are kept in the evidence folder (or in `$BASELINE_EVIDENCE`, which its
tests use), and it stops if the tree or the commit changes. A full run copies them into
`results/phase0` at the end, to be committed.

The rules the results are judged by were written down before the runs, in
`docs/engineering-notes.md` (2026-12-21, "decided before the baseline", and 2026-12-22).
Each run's HDR log, the server's output and the mutex profile are kept outside the repo,
with the rest of the evidence.

**What these numbers don't show:** one process on one machine, under WSL, with the server
and the generator on separate CPUs of the same machine and talking over 127.0.0.1. There is
no network, no replication and no sharding yet.

## Phase 1

The Phase 1 measurements: a three-replica `assignd` group on one machine, driven by the
open-loop assignment load generator, with batching on and off. The settings and the rules
were written down before the runs, in
`docs/notes/2026-12-24-phase-1-measurements-decided-before-the-runs.md`.

| File | What it is |
|---|---|
| `phase1.sh` | Runs every setting, three times each, in rounds (in WSL), each against a fresh group started by `tools/assigntest.sh`. Each run is made at most once per commit in its folder (once as a trial, once in the records, which only a whole call makes) and recorded however it ends (`runN.status`), never run again; a whole run copies every result and status into `results/phase1` and writes the summary there. A call with setting-name prefixes is a trial: its runs go to a trials folder of their own, never into `results/phase1`, and a whole run does not reuse them |
| `summarize_phase1.py` | The settings, the checks a run must pass to count, and the summary: medians of three runs per setting, the provisional latency limit (every run's assign p99 under 500 ms), the highest rate within it, and whether the 500 assigns/s target was met |
| `test_summarize_phase1.py` | Tests of those checks and the summary on made-up results, run in CI |
| `test_phase1.sh` | Tests of `phase1.sh` with a fake `tools/assigntest.sh`, run in CI |
| `../tools/test_assigntest.sh` | Tests of `tools/assigntest.sh`'s checks with a fake `assignd` and `assignload`, run in CI |
| `plot_phase1.py` | Draws the commit-latency, assigns-per-second and assign-latency charts from `summary.json` |

```sh
bash bench/phase1.sh              # about an hour (anticipated, not yet encountered); a setting's name prefix makes a trial
python bench/summarize_phase1.py
python bench/plot_phase1.py       # needs matplotlib (requirements.txt)
```

The settings run with batching on and off through `assignd -batch`, which the batching
pull request (#29) adds; until it is on main, `phase1.sh` has nothing to compare and its
runs fail at the replicas' start. No result is in `results/phase1` yet. After a whole
run, commit `results/phase1` as it is, the runs that did not count included. A whole run
at a later commit replaces that folder; git history keeps the earlier set. `phase1.sh`
runs only from a commit on main, one call at a time.

An AI tool wrote these scripts; I have not reviewed them. Who ran each measurement is
said in its notes.

### What these numbers don't show

- A network: the three replicas and the generator are processes on one laptop under
  WSL 2, talking over 127.0.0.1.
- Separate disks: all three replicas' logs sync to one shared virtual disk.
- Separate machines' CPUs: the processes share the laptop's CPUs, pinned apart.
- More than one shard.

