. "$(dirname "$0")/fixture.sh"
printf '%s\n' "{\"host\":\"fixture\",\"projects\":{\"$d/src\":{}}}" > "$d/remote.json"
limit() { printf '{"*":{"RLOCK_MEMORY_GB":"%s"}}\n' "$1" > "$d/pc/.config/rlock/worker.json"; }
cat > use.sh <<'SH2'
for _ in $(seq "$1"); do
    python3 -c 'import sys, time; held = b"x" * (130 << 20); time.sleep(float(sys.argv[1]))' "$2" &
done
wait
echo finished
SH2
run() {
    code=0
    rlock run -target pc -- "$@" > "$d/out" 2> "$d/err" || code=$?
    cat "$d/err"
}

limit 0.2
run bash use.sh 1 1.25
test "$code" = 0
grep -qx finished "$d/out"

run bash use.sh 2 75.25
test "$code" = 137
grep -q 'stopping this run: it is using .* of memory and a run may use 204 MB' "$d/err"
never grep -q finished "$d/out"
never pgrep -f ' 75\.25$'
RLOCK_DIR="$d/pc/state" rlock status | grep -q 'heavy: free'
test "$(grep -c '"outcome":"failed","exit_code":137' "$d"/pc/state/history/*.jsonl)" = 1

limit lots
run sh -c 'echo x > "$FIXTURE/ran"'
test "$code" = 2
grep -q 'RLOCK_MEMORY_GB must be a number above 0, not "lots"' "$d/err"
test ! -e "$d/ran"

printf '{}\n' > "$d/pc/.config/rlock/worker.json"
run bash use.sh 2 1.25
test "$code" = 0
echo "Memory limit checks passed"
