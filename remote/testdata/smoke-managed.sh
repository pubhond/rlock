# Run from repo root with bash. All worker commands go to the fixture host.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
. "$here/fixture.sh"
if ! command -v rsync >/dev/null; then
    cp "$here/mlsync/rsync" "$d/bin/rsync"
fi
cat > "$d/remote.json" <<JSON
{"host":"fixture","ml_sync":true,"projects":{"$d/src":{}}}
JSON
printf '%s\n' '{"*":{"RLOCK_MIN_FREE_GB":"999999999"}}' > "$d/pc/.config/rlock/worker.json"
if rlock run -detach -- true 2>"$d/error"; then exit 1; fi
grep -q 'insufficient disk space' "$d/error"
echo '{}' > "$d/pc/.config/rlock/worker.json"
mkdir -p .venv lib/a.egg-info
touch .venv/omit lib/a.egg-info/omit
field() { sed -nE "s/.*\"$1\": *\"([^\"]+)\".*/\1/p"; }
submit() { rlock run -target pc -detach "$@" | field job_id; }
await_status() {
    for _ in {1..100}; do
        state=$(rlock job status "$1" -json | field status)
        if [[ $state == "$2" ]]; then return; fi
        sleep 0.1
    done
    rlock job status "$1" -json >&2
    exit 1
}
id=$(submit -- sh -ec '
  test ! -e .venv/omit
  test ! -e lib/a.egg-info/omit
  sleep 0.3
  echo first
  echo second
  echo error >&2
  dd if=/dev/zero of="$RLOCK_ARTIFACTS/model" bs=1048576 count=12 2>/dev/null
  cp "$RLOCK_ARTIFACTS/model" checkpoint
')
await_status "$id" succeeded
page=$(rlock job logs "$id" -stream stdout -offset 0 -max-bytes 5 -json)
grep -q '"content":"first"' <<< "$page"
grep -q '"next_byte_offset":5' <<< "$page"
grep -q '"truncated":true' <<< "$page"
rlock job logs "$id" -stream stdout -tail 1 -json | grep -q 'second'
rlock job logs "$id" -stream stderr -json | grep -q 'error'
rlock job list -limit 1 -json | grep -q "$id"
rlock job collect "$id"
test "$(wc -c < checkpoint)" = 12582912
cmp checkpoint "$(find .rlock-artifacts -name model -print -quit)"
slow=$(submit -timeout 1s -- sleep 60)
await_status "$slow" timed_out
echo 'managed job smoke passed'
