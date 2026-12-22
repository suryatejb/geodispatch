# Benchmarks

The Phase 0 baseline: one `indexd` on one machine, driven by the open-loop load generator.

| File | What it is |
|---|---|
| `baseline.sh` | Runs every setting of the baseline, three times each (in WSL or Linux). It is resumable: a run whose result is already saved, from a commit with the same code, is skipped |
| `summarize.py` | Reads the result files and writes `results/phase0/summary.md` and `summary.json`: medians of the valid runs, the profiling-overhead check and the lock rule |
| `plot.py` | Draws the charts in `charts/` from `summary.json` and the result files |
| `results/phase0/<setting>/run<N>.json` | One file per run, as `cmd/loadgen` wrote it: the settings, the server's own description, rates, latencies, per-second counts |

To repeat it:

```sh
bash bench/baseline.sh            # about 75 minutes; or give a setting's name prefix
python bench/summarize.py
python bench/plot.py              # needs matplotlib (requirements.txt)
```

The rules the results are judged by were written down before the runs, in
`docs/engineering-notes.md` (2026-12-21, "decided before the baseline", and 2026-12-22).
Each run's HDR log, the server's output and the mutex profile are kept outside the repo,
with the rest of the evidence.

**What these numbers don't show:** one process on one machine, under WSL, with the server
and the generator on separate CPUs of the same machine and talking over 127.0.0.1. There is
no network, no replication and no sharding yet.
