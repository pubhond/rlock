. "$(dirname "$0")/fixture.sh"
printf '%s\n' "{\"host\":\"fixture\",\"projects\":{\"$d/src\":{}}}" > "$d/remote.json"
cat > steps.sh <<'SH'
set -m
trap ':' INT
echo x > "$FIXTURE/first"
sleep 71 & wait $!
echo x > "$FIXTURE/second"
sleep 72 & wait $!
sleep 72
echo x > "$FIXTURE/third"
SH
rlock run -target pc -- bash steps.sh > "$d/out" 2> "$d/err" &
run=$!
until [ -e "$d/first" ]; do sleep 0.1; done
kill -INT "$run"
code=0
wait "$run" || code=$?
cat "$d/err"
test "$code" = 130
grep -q 'was cancelled on fixture' "$d/err"
test ! -e "$d/third"
test -z "$(ls "$d/pc/.cache/rlock/jobs")"
never pgrep -f '^sleep 7[12]$'
RLOCK_DIR="$d/pc/state" rlock status | grep -q 'heavy: free'
grep -q '"outcome":"interrupted"' "$d"/local/history/*.jsonl
rm -f "$d/first"
rlock run -target pc -- sh -c 'sleep 73; echo x > "$FIXTURE/late"' > "$d/out" 2> "$d/err" &
run=$!
until grep -q dispatching "$d/err"; do sleep 0.02; done
until ls "$d"/pc/.cache/rlock/jobs/*/pid >/dev/null 2>&1; do :; done
kill -INT "$run"
code=0
wait "$run" || code=$?
cat "$d/err"
test "$code" = 130
test ! -e "$d/late"
test -z "$(ls "$d/pc/.cache/rlock/jobs")"
never pgrep -f '^sleep 73$'
dead=0123456789abcdef0123456789abcdef
mkdir -p "$d/pc/.cache/rlock/jobs/$dead"
sh -c 'echo $$' | tr -d '\n' > "$d/pc/.cache/rlock/jobs/$dead/pid"
touch "$d/pc/.cache/rlock/jobs/$dead/stdout" "$d/pc/.cache/rlock/jobs/$dead/stderr"
never env HOME="$d/pc" timeout 20 rlock worker follow "$dead" 2> "$d/err"
grep -q 'did not finish' "$d/err"
HOME="$d/pc" rlock worker clean "$dead"
test ! -e "$d/pc/.cache/rlock/jobs/$dead"
echo "Remote cancellation checks passed"
