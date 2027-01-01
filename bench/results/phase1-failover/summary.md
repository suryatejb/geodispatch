# The failover at production's timing (tick 100ms, 10 ticks)

| Run | Counts | New leader's line (ms) | Writable again (ms) | Every client (ms) | Longest gap (ms) |
|---|---|---|---|---|---|
| 1 | yes | 1474 | 1515 | 1519 | 1518 |
| 2 | yes | 1506 | 1517 | 1517 | 1521 |
| 3 | yes | 1290 | 1313 | 1319 | 1313 |
| 4 | yes | 1857 | 1884 | 1886 | 1886 |
| 5 | yes | 1643 | 1679 | 1679 | 1682 |
| 6 | yes | 1832 | 1852 | 1854 | 1855 |
| 7 | yes | 1781 | 1791 | 1791 | 1814 |
| 8 | yes | 1639 | 1656 | 1657 | 1659 |
| 9 | yes | 1627 | 1659 | 1662 | 1663 |
| 10 | yes | 1394 | 1399 | 1408 | 1399 |
| median | | 1633 | 1657 | 1659 | 1661 |
| max | | 1857 | 1884 | 1886 | 1886 |

Target (writable again within 2 s in every run): met. Every client within it in every run: yes.
Timeline drawn: run 8 (the lower of the two middle runs by time to writable again).
Commit: 708bc99a4376d6641a6676b52932fce75642d852.
Where it ran: kernel 6.6.87.2-microsoft-standard-WSL2; 13th Gen Intel(R) Core(TM) i7-13620H; 6932 MiB memory; CPUs 0-7 of 16; go1.26.12 linux/amd64, GOFLAGS=.
