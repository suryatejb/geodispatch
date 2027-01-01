## 2026-12-20: end of the load-generator session

- **CI:** green on all four pull requests. Go is now installed in CI from `go.mod` and
  checked against `tools/go.sha256`. The concurrency test runs in its own job: 8 min 46 s
  to 8 min 48 s of a 40-minute limit. The main test job now takes under 2 minutes.
- **Local memory:** WSL had about 6.4 GB available before each heavy step. The largest
  peak was the vulnerability scan, at about 1.07 GB. A load-generator proof run (server and
  generator together) peaked at 269 MB, and the race-detector tests at 269 MB.
- **Next:** the baseline. Before it, decide whether update latency under query load needs
  a change to the index's single lock: the concurrency test showed writers waiting behind
  readers on 2 cores.

