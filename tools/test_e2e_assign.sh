#!/usr/bin/env bash
# Tests of tools/e2e_assign.sh with a fake tools/assigntest.sh (E2E_ASSIGNTEST), so that
# each of its own checks has a run it must fail: the run script's exit status, a run that
# left no result or more than one, and a result that does not pass tools/e2e_check.py.
# The real run is CI's e2e job. Needs git and python3. Exits 1 if any case fails.
set -uo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
# The fake: FAKE says what it does. It writes, as the real script would, a result built
# from this checkout's HEAD into GEODISPATCH_EVIDENCE, with every field the checks read.
cat > "$work/fake.sh" <<'FAKE'
#!/usr/bin/env bash
set -eu
write() {
  python3 - "$1" "$(git rev-parse HEAD)" "$2" <<'PY'
import json, sys
sys.path.insert(0, "tools")
import test_e2e_check as t
d = t.good()
d["git_commit"] = d["server"]["info"]["git_commit"] = sys.argv[2]
if sys.argv[3] == "invalid":
    d["valid"], d["invalid_because"] = False, ["planted"]
with open(sys.argv[1], "w", encoding="utf-8") as f:
    json.dump(d, f)
PY
}
case "$FAKE" in
  good) write "$GEODISPATCH_EVIDENCE/a.json" good ;;
  invalid) write "$GEODISPATCH_EVIDENCE/a.json" invalid; exit 3 ;;
  replica) write "$GEODISPATCH_EVIDENCE/a.json" good; exit 1 ;;
  none) exit 1 ;;
  two) write "$GEODISPATCH_EVIDENCE/a.json" good; write "$GEODISPATCH_EVIDENCE/b.json" good ;;
esac
FAKE

fails=0
case_() { # case_ <name> <FAKE> <want exit> <want text>
  local s=0
  FAKE="$2" E2E_ASSIGNTEST="$work/fake.sh" timeout 60 bash tools/e2e_assign.sh > "$work/$1.txt" 2>&1 || s=$?
  if [ "$s" = "$3" ] && grep -q -- "$4" "$work/$1.txt"; then
    echo "ok: $1"
  else
    echo "FAILED: $1 (exit $s, want $3 and '$4')"
    cat "$work/$1.txt"
    fails=$((fails + 1))
  fi
}
case_ "a run that counts passes" good 0 "the run counts, and every check ran"
case_ "an invalid run fails, saying why" invalid 1 "assignload says the run is invalid"
case_ "a valid result from a run script that failed fails" replica 1 "exited with status 1"
case_ "a run that left no result fails" none 1 "left no result"
case_ "a run that left two results fails" two 1 "expected one result, found 2"

[ "$fails" = 0 ] || { echo "$fails case(s) failed"; exit 1; }
echo "all cases passed"
