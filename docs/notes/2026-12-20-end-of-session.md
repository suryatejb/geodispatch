## 2026-12-20: end of session

- **CI:** green on all three pull requests. The race-detector test job took 10 min 18 s on
  #2 and 8 min 23 s on #3, both of a 15-minute limit. Every other job took under 2 minutes.
- **Local memory:** WSL had about 6.4 GB available before each heavy step. The largest
  peak was the vulnerability scan, at about 0.96 GB. The race-detector tests peaked at
  263 MB, and the restored concurrency test at 118 MB. Peaks were read from
  `/usr/bin/time -v` and are saved with the evidence.
- **Not yet done:** the load generator (PR 4) and the baseline measurements (PR 5).

