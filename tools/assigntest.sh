#!/usr/bin/env bash
# One assignment-load run against a fresh three-replica assignd group on this machine.
#
#   bash tools/assigntest.sh <label> -duration <N>s [other assignload flags...]
#
# Environment:
#   REPLICA_CPUS  three CPU lists, one per replica (default "0-1 2-3 4-5")
#   LOADGEN_CPUS  CPUs for assignload (default 6-9)
#   SERVER_FLAGS  extra assignd flags for every replica, e.g. "-batch=false"
#   GEODISPATCH_EVIDENCE  output directory (default: the Windows evidence folder, from WSL)
#   ASSIGNTEST_BIN_DIR    for this script's own tests only: take assignd and assignload
#                         from there instead of building them (bench/phase1.sh unsets it)
#
# The three replicas start together with -new, each with its own data directory (under
# TMPDIR, else /tmp; the script accepts only an ext4 file system there, as findmnt names
# it, since a tmpfs or a Windows drive would give other sync costs, and records it in the
# result's note), its own tmpfs marker directory and -metrics, on 127.0.0.1 ports below
# the ephemeral range. Once one of them serves geodispatch_raft_is_leader 1, the script
# checks that every replica's server info names its own CPU list, GOMAXPROCS 2 and the
# same settings, then assignload runs against the leader, and reads its metrics. The note
# also records the kernel, the CPU model and the memory. -duration must be whole seconds;
# the generator gets two minutes for its vehicles, the run, its 15 s drain, its 15 s wait
# for the completes, its final read of the metrics, and a minute for its files; the
# replicas 45 s more than that.
#
# Exit status: the generator's (3 means an invalid run), or 1 if a replica was not running
# at the end or did not stop cleanly, or no leader was found within 15 s (or every replica
# had stopped), or a replica's server info was not as started; 2 if an argument or a flag
# is wrong or the data directories would not be on ext4. Each replica's
# output is saved beside the result, as <result>-replica<N>.log.
set -euo pipefail

[ $# -gt 0 ] || { echo "usage: assigntest.sh <label> -duration <N>s [assignload flags...]" >&2; exit 2; }
label="$1"
shift
seconds=""
args=("$@")
for i in "${!args[@]}"; do
  case "${args[$i]}" in
    -duration=*|--duration=*) value="${args[$i]#*=}" ;;
    -duration|--duration) value="${args[$((i + 1))]:-}" ;;
    *) continue ;;
  esac
  [[ "$value" =~ ^([0-9]+)s$ ]] || { echo "assigntest.sh: -duration must be whole seconds, like 60s; got '$value'" >&2; exit 2; }
  seconds="${BASH_REMATCH[1]}"
done
[ -n "$seconds" ] || { echo "assigntest.sh: give -duration <N>s" >&2; exit 2; }
loadgen_limit=$((120 + seconds + 1 + 15 + 15 + 60))
replica_limit=$((loadgen_limit + 45))

read -r -a cpus <<< "${REPLICA_CPUS:-0-1 2-3 4-5}"
[ ${#cpus[@]} = 3 ] || { echo "assigntest.sh: REPLICA_CPUS must name three CPU lists" >&2; exit 2; }
loadgen_cpus="${LOADGEN_CPUS:-6-9}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if [ -z "${GEODISPATCH_EVIDENCE:-}" ]; then
  windows="$(cmd.exe /c 'echo %LOCALAPPDATA%' 2>/dev/null | tr -d '\r')"
  GEODISPATCH_EVIDENCE="$(wslpath "$windows")/geodispatch/evidence/$(date +%F)"
fi
export GEODISPATCH_EVIDENCE
mkdir -p "$GEODISPATCH_EVIDENCE"

work="" shm="" pids=()
cleanup() {
  local p
  trap '' INT TERM HUP # a second signal must not cut the cleanup short
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  for p in "${pids[@]}"; do wait "$p" 2>/dev/null || true; done
  rm -rf ${work:+"$work"} ${shm:+"$shm"}
}
trap cleanup EXIT
# A signal ends the script through cleanup, which stops the replicas and the generator
# (each under timeout, which passes the signal on). With a trap set, bash runs it only
# once the command in the foreground has ended, so the generator and the replicas run in
# the background and are waited for; the shorter steps (the builds, the checks) run in
# the foreground, and a signal during one waits for it to end.
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
work="$(mktemp -d)"
fs="$(findmnt -no FSTYPE -T "$work")"
if [ "$fs" != ext4 ]; then
  echo "assigntest.sh: the data directories would be on $fs, not ext4, so syncs would cost something else; set TMPDIR to a directory on the Linux disk" >&2
  exit 2
fi
shm="$(mktemp -d /dev/shm/geodispatch-assigntest.XXXXXX)"
if [ -n "${ASSIGNTEST_BIN_DIR:-}" ]; then
  cp "$ASSIGNTEST_BIN_DIR/assignd" "$ASSIGNTEST_BIN_DIR/assignload" "$work/"
else
  (cd "$root" && go build -o "$work/assignd" ./cmd/assignd && go build -o "$work/assignload" ./cmd/assignload)
fi

# Six free ports on 127.0.0.1, below the ephemeral range (32768 and up), so that no
# outgoing connection takes one between this check and the replicas' start.
mapfile -t ports < <(python3 - <<'PY'
import random, socket
ports = []
for p in random.sample(range(20000, 32000), 400):
    with socket.socket() as s:
        try:
            s.bind(("127.0.0.1", p))
        except OSError:
            continue
    ports.append(p)
    if len(ports) == 6:
        break
print("\n".join(map(str, ports)))
PY
)
[ ${#ports[@]} = 6 ] || { echo "assigntest.sh: found no six free ports" >&2; exit 1; }
peers="1=127.0.0.1:${ports[0]},2=127.0.0.1:${ports[1]},3=127.0.0.1:${ports[2]}"
for id in 1 2 3; do
  mkdir -p "$work/data$id" "$shm/r$id"
  # shellcheck disable=SC2086 # SERVER_FLAGS is a list of flags
  timeout "$replica_limit" taskset -c "${cpus[$((id - 1))]}" "$work/assignd" -id "$id" -peers "$peers" \
    -listen "127.0.0.1:${ports[$((id + 2))]}" -data "$work/data$id" -tmpfs-dir "$shm/r$id" -new \
    -metrics 127.0.0.1:0 ${SERVER_FLAGS:-} > "$work/replica$id.out" 2>&1 &
  pids+=($!)
done

# The leader: the replica whose metrics say it leads, within 15 s.
target="" metrics="" running=3
SECONDS=0
while [ "$SECONDS" -lt 15 ] && [ "$running" != 0 ]; do
  running=0
  for p in "${pids[@]}"; do
    if kill -0 "$p" 2>/dev/null; then running=$((running + 1)); fi
  done
  for id in 1 2 3; do
    line="$(grep -m1 '^assignd: id=' "$work/replica$id.out" || true)"
    m="$(grep -o 'metrics=[0-9.:]*' <<< "$line" | cut -d= -f2 || true)"
    [ -n "$m" ] || continue
    if python3 -c 'import sys, urllib.request; sys.exit(0 if "\ngeodispatch_raft_is_leader 1\n" in urllib.request.urlopen(sys.argv[1], timeout=1).read().decode() else 1)' "http://$m/metrics" 2>/dev/null; then
      target="$(grep -o 'listen=[0-9.:]*' <<< "$line" | cut -d= -f2)" metrics="$m" leader="$id"
      break 2
    fi
  done
  sleep 0.1
done
if [ -z "$target" ]; then
  if [ "$running" = 0 ]; then
    echo "assigntest.sh: every replica had stopped before one led" >&2
  else
    echo "assigntest.sh: no replica led within 15 s" >&2
  fi
  for id in 1 2 3; do echo "--- replica $id" >&2; cat "$work/replica$id.out" >&2; done
  exit 1
fi
echo "assigntest.sh: replica $leader leads; assignload runs against $target"

# Every replica as started: its own CPU list, GOMAXPROCS 2, and the same settings as the
# others (every server info label but id and cpus), from its own metrics.
urls=()
for id in 1 2 3; do
  urls+=("http://$(grep -m1 '^assignd: id=' "$work/replica$id.out" | grep -o 'metrics=[0-9.:]*' | cut -d= -f2)/metrics")
done
if ! python3 - "${cpus[@]}" "${urls[@]}" <<'PY'
import re, sys, urllib.request
cpus, urls = sys.argv[1:4], sys.argv[4:7]
infos = []
for i, url in enumerate(urls):
    text = urllib.request.urlopen(url, timeout=5).read().decode()
    m = re.search(r"^geodispatch_server_info\{(.*)\} ", text, re.M)
    info = dict(re.findall(r'(\w+)="([^"]*)"', m.group(1))) if m else {}
    if info.get("cpus") != cpus[i] or info.get("gomaxprocs") != "2":
        sys.exit(f"assigntest.sh: replica {i + 1} reports CPUs {info.get('cpus')!r} and GOMAXPROCS {info.get('gomaxprocs')!r}, not {cpus[i]!r} and '2'")
    infos.append({k: v for k, v in info.items() if k not in ("id", "cpus")})
for i, info in enumerate(infos[1:], 2):
    if info != infos[0]:
        sys.exit(f"assigntest.sh: replica {i}'s settings differ from replica 1's: {sorted(set(info.items()) ^ set(infos[0].items()))}")
PY
then
  exit 1
fi

# The machine's part first; summarize_phase1.py keeps what comes before "; leader:".
machine="kernel $(uname -r), $(sed -n 's/^model name[[:space:]]*: //p' /proc/cpuinfo | head -1), $(nproc --all) CPUs, $(awk '/MemTotal/ {printf "%.1f GiB", $2 / 1048576}' /proc/meminfo) of memory"
note="three assignd replicas on CPUs ${cpus[*]}, assignload on CPUs $loadgen_cpus (taskset); replica data directories on $fs (findmnt); $machine; leader: replica $leader; extra assignd flags: '${SERVER_FLAGS:-}'"
status=0
# Its output is shown once it has ended (the "result:" line among it).
timeout "$loadgen_limit" taskset -c "$loadgen_cpus" "$work/assignload" -target "$target" -metrics "http://$metrics/metrics" \
  -label "$label" -note "$note" "$@" > "$work/assignload.out" &
pids+=($!)
wait "${pids[3]}" || status=$?
pids=("${pids[@]:0:3}")
cat "$work/assignload.out"

replica_status=0
for id in 1 2 3; do
  p="${pids[$((id - 1))]}" s=0
  if ! kill -0 "$p" 2>/dev/null; then
    wait "$p" || s=$?
    echo "assigntest.sh: replica $id was not running at the end of the run (exit status $s)" >&2
    replica_status=1
  else
    kill -TERM "$p" 2>/dev/null || true
    wait "$p" || s=$?
    if [ "$s" != 0 ]; then
      echo "assigntest.sh: replica $id did not stop cleanly (exit status $s)" >&2
      replica_status=1
    fi
  fi
done
pids=()
result="$(sed -n 's/^result: //p' "$work/assignload.out")"
if [ -n "$result" ]; then
  for id in 1 2 3; do cp "$work/replica$id.out" "${result%.json}-replica$id.log"; done
fi
if [ "$status" != 0 ]; then
  exit "$status"
fi
[ "$replica_status" = 0 ] || exit 1
