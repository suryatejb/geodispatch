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
