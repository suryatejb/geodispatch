#!/usr/bin/env bash
# Tests of tools/assigntest.sh's own checks, with a fake assignd and a fake assignload
# (ASSIGNTEST_BIN_DIR): a replica that stops during the run, one that does not stop
# cleanly, no leader, an invalid run, data directories on a tmpfs, and wrong flags. Each fake replica
# serves its leadership on 127.0.0.1; nothing else is used.
#
#   bash tools/test_assigntest.sh
#
# Needs python3, timeout, taskset, findmnt and two CPUs. Exits 1 if any case fails, or if a
# fake is left running.
set -uo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
bin="$work/bin"
mkdir -p "$bin" "$work/ev" "$work/tmp"

cat > "$bin/assignd" <<'FAKE'
#!/usr/bin/env python3
# Fake assignd: prints the start line, serves geodispatch_raft_is_leader (1 for replica 1,
# unless FAKE_NO_LEADER) and a server info with its real CPU affinity (or "99" if it is
# FAKE_WRONG_CPUS_ID) and a batch label ("false" if it is FAKE_FLAG_ID), exits 7 after a
# second if it is FAKE_DIE_ID, and on SIGTERM exits FAKE_TERM_EXIT if it is FAKE_TERM_ID,
# else 0.
import http.server, os, signal, sys, threading, time
a = sys.argv[1:]
v = {a[i]: a[i + 1] for i in range(len(a) - 1) if a[i].startswith("-") and not a[i + 1].startswith("-")}
me = v["-id"]
lead = "1" if me == "1" and not os.environ.get("FAKE_NO_LEADER") else "0"
def ranges(cpus):
    out, cpus = [], sorted(cpus)
    while cpus:
        lo = hi = cpus.pop(0)
        while cpus and cpus[0] == hi + 1:
            hi = cpus.pop(0)
        out.append(str(lo) if lo == hi else f"{lo}-{hi}")
    return ",".join(out)
cpus = "99" if os.environ.get("FAKE_WRONG_CPUS_ID") == me else ranges(os.sched_getaffinity(0))
batch = "false" if os.environ.get("FAKE_FLAG_ID") == me else "true"
info = 'geodispatch_server_info{batch="%s",cpus="%s",gomaxprocs="2",id="%s",server="assignd"} 1' % (batch, cpus, me)
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = f"# fake\n{info}\ngeodispatch_raft_is_leader {lead}\n".encode()
        self.send_response(200); self.end_headers(); self.wfile.write(body)
    def log_message(self, *_):
        pass
srv = http.server.HTTPServer(("127.0.0.1", 0), H)
threading.Thread(target=srv.serve_forever, daemon=True).start()
code = int(os.environ.get("FAKE_TERM_EXIT", "0")) if os.environ.get("FAKE_TERM_ID") == me else 0
signal.signal(signal.SIGTERM, lambda *_: os._exit(code))
print(f"assignd: id={me} raft=x listen={v['-listen']} metrics=127.0.0.1:{srv.server_port} tick=100ms election-ticks=10", flush=True)
if os.environ.get("FAKE_DIE_ID") in (me, "all"):
    time.sleep(1)
    os._exit(7)
while True:
    time.sleep(1)
FAKE

cat > "$bin/assignload" <<'FAKE'
#!/usr/bin/env python3
# Fake assignload: writes a result recording its flags, waits two seconds (or
# FAKE_LOADGEN_SLEEP), and exits FAKE_LOADGEN_EXIT (default 0).
import json, os, sys, time
a = sys.argv[1:]
v = {a[i]: a[i + 1] for i in range(0, len(a) - 1, 2)}
path = os.path.join(os.environ["GEODISPATCH_EVIDENCE"], "assignload-" + v["-label"] + ".json")
json.dump({"config": {"note": v["-note"]}, "target": v["-target"]}, open(path, "w"))
print("result:", path, flush=True)
time.sleep(int(os.environ.get("FAKE_LOADGEN_SLEEP", "2")))
sys.exit(int(os.environ.get("FAKE_LOADGEN_EXIT", "0")))
FAKE
chmod +x "$bin/assignd" "$bin/assignload"

fails=0
run() { # run <name> [VAR=value...] [-- assigntest flags]: the script under env, output in $work/<name>.txt; prints its exit status
  local name=$1; shift
  local vars=() flags=(-duration 1s)
  while [ $# -gt 0 ]; do
    if [ "$1" = -- ]; then shift; flags=("$@"); break; fi
    vars+=("$1"); shift
  done
  # assigntest.sh copies the fakes into its own folder under TMPDIR: $work/tmp, unless the
  # case gives another.
  env TMPDIR="$work/tmp" ASSIGNTEST_BIN_DIR="$bin" GEODISPATCH_EVIDENCE="$work/ev" REPLICA_CPUS="0 1 0" LOADGEN_CPUS=0 "${vars[@]}" \
    timeout 120 bash "$repo/tools/assigntest.sh" "$name" "${flags[@]}" > "$work/$name.txt" 2>&1
  echo $?
}
verdict() { # verdict <case> <status of the check> <name>
  local left
  left="$(pgrep -fc "$work/tmp/" || true)"
  if [ "$2" = 0 ] && [ "$left" = 0 ]; then
    echo "ok: $1"
  else
    echo "FAILED: $1 (fakes left running: $left)"; fails=$((fails + 1)); cat "$work/$3.txt"
  fi
}

s=$(run good)
[ "$s" = 0 ] && [ -f "$work/ev/assignload-good-replica3.log" ] && grep -q '^result: ' "$work/good.txt" &&
  grep -q 'replica data directories on ext4 (findmnt); kernel [^,]*, .*, [0-9]* CPUs, [0-9.]* GiB of memory; leader: replica 1;' "$work/ev/assignload-good.json"
verdict "a good run exits 0, shows the generator's result line, saves every replica's log, and records the data's file system, the machine and the leader" $? good

s=$(run invalid FAKE_LOADGEN_EXIT=3)
[ "$s" = 3 ]
verdict "an invalid run exits with the generator's 3" $? invalid

s=$(run died FAKE_DIE_ID=2)
[ "$s" = 1 ] && grep -q 'replica 2 was not running at the end of the run (exit status 7)' "$work/died.txt"
verdict "a replica that stopped during the run fails it, with its exit status" $? died

s=$(run unclean FAKE_TERM_ID=3 FAKE_TERM_EXIT=5)
[ "$s" = 1 ] && grep -q 'replica 3 did not stop cleanly (exit status 5)' "$work/unclean.txt"
verdict "a replica that does not stop cleanly fails the run" $? unclean

s=$(run noleader FAKE_NO_LEADER=1)
[ "$s" = 1 ] && grep -q 'no replica led within 15 s' "$work/noleader.txt" && ! grep -q '^result:' "$work/noleader.txt"
verdict "no leader within 15 s fails before the generator runs" $? noleader

SECONDS=0
s=$(run allstopped FAKE_NO_LEADER=1 FAKE_DIE_ID=all)
took=$SECONDS
[ "$s" = 1 ] && grep -q 'every replica had stopped before one led' "$work/allstopped.txt" &&
  ! grep -q 'no replica led within 15 s' "$work/allstopped.txt" && [ "$took" -lt 10 ]
verdict "replicas that all stop before one leads end the wait early ($took s)" $? allstopped

if [ -d /dev/shm ] && [ "$(stat -f -c %T /dev/shm)" = tmpfs ]; then
  s=$(run ontmpfs TMPDIR=/dev/shm)
  [ "$s" = 2 ] && grep -q 'would be on tmpfs, not ext4' "$work/ontmpfs.txt"
  verdict "data directories on a tmpfs are refused" $? ontmpfs
else
  echo "FAILED: no tmpfs at /dev/shm to test the refusal with"; fails=$((fails + 1))
fi

s=$(run wrongcpus FAKE_WRONG_CPUS_ID=2)
[ "$s" = 1 ] && grep -q "replica 2 reports CPUs '99' and GOMAXPROCS '2', not '1' and '2'" "$work/wrongcpus.txt" && ! grep -q '^result:' "$work/wrongcpus.txt"
verdict "a replica not on its own CPU list stops the run before the generator" $? wrongcpus

s=$(run flags FAKE_FLAG_ID=3)
[ "$s" = 1 ] && grep -q "replica 3's settings differ from replica 1's" "$work/flags.txt" && ! grep -q '^result:' "$work/flags.txt"
verdict "a replica started with other settings stops the run before the generator" $? flags

s=$(run fraction -- -duration 1.5s)
[ "$s" = 2 ] && grep -q 'must be whole seconds' "$work/fraction.txt"
verdict "a -duration that is not whole seconds is refused" $? fraction

s=$(run noduration -- -rate 10)
[ "$s" = 2 ] && grep -q 'give -duration' "$work/noduration.txt"
verdict "a missing -duration is refused" $? noduration

s=$(run twocpus 'REPLICA_CPUS=0 0')
[ "$s" = 2 ] && grep -q 'REPLICA_CPUS must name three CPU lists' "$work/twocpus.txt"
verdict "REPLICA_CPUS without three lists is refused" $? twocpus

# A signal to the script while the generator runs (it sleeps 60 s): the script ends within
# seconds, with 128 plus the signal, and leaves no replica or generator running.
env TMPDIR="$work/tmp" ASSIGNTEST_BIN_DIR="$bin" GEODISPATCH_EVIDENCE="$work/ev" REPLICA_CPUS="0 1 0" LOADGEN_CPUS=0 \
  FAKE_LOADGEN_SLEEP=60 bash "$repo/tools/assigntest.sh" signal -duration 1s > "$work/signal.txt" 2>&1 &
runner=$!
for _ in $(seq 300); do [ -e "$work/ev/assignload-signal.json" ] && break; sleep 0.1; done
t0=$SECONDS
kill -TERM "$runner"; wait "$runner"; s=$?
[ -e "$work/ev/assignload-signal.json" ] && [ "$s" = 143 ] && [ $((SECONDS - t0)) -lt 20 ]
verdict "a signal during the run stops the generator and the replicas at once" $? signal

[ "$fails" = 0 ] || { echo "$fails case(s) failed"; exit 1; }
echo "all cases passed"
