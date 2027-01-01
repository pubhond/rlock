unset RLOCK_HELD RLOCK_WORKER RLOCK_LOGGED
. "$(dirname "$0")/../../remote/testdata/fixture.sh"

fail() {
    echo "FAIL: $*"
    for f in "$d"/*.log; do echo "== $f"; tail -n 20 "$f"; done
    exit 1
}
until_true() {
    for _ in $(seq 100); do
        if "$@" > /dev/null 2>&1; then return 0; fi
        sleep 0.1
    done
    fail "never happened: $*"
}
is_free() { rlock status | grep -q '^heavy: free'; }
is_held() { rlock status | grep -q '^heavy: HELD'; }
follow() { timeout 20 rlock logs "$1" > "$d/follow.log" 2>&1 || fail "rlock logs $1 exited $?"; }
piped_to() {
    local out=$1
    shift
    { "$@" 2>&1 & echo $! > "$d/pid"; wait; } | cat > "$out" &
}

mkdir -p "$d/local/history"
for command in \
    'echo file-output; sleep 3' 'echo piped-output; sleep 3' 'echo first-job' 'echo second-job' 'exit 7' \
    'yes rlock-smoke-marker' 'sleep 3' "touch $d/ran" 'echo bg-output; (sleep 6; echo bg-late) &' \
    'echo term-output; sleep 8; echo term-end' 'rlock run -- echo inner-line; sleep 2' 'echo inner-line'; do
    printf '{"start":"%s","project":"src","command":"%s","outcome":"failed","peak_mem_bytes":1048576}\n' \
        "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$command"
done > "$d/local/history/$(date +%F).jsonl"

echo "follow a job writing to a file"
rlock run -- sh -c 'echo file-output; sleep 3' > "$d/job.log" 2>&1 &
pid=$!
until_true grep -q '^file-output' "$d/job.log"
follow "$pid"
grep -q '  file-output$' "$d/follow.log" || fail "output missing"
grep -q '  ended  exit 0$' "$d/follow.log" || fail "end line missing"
wait "$pid"

echo "follow a piped job"
piped_to "$d/piped.log" rlock run -- sh -c 'echo piped-output; sleep 3'
until_true grep -q '^piped-output' "$d/piped.log"
follow "$(cat "$d/pid")"
grep -q '  piped-output$' "$d/follow.log" || fail "output missing"
grep -q '  ended  exit 0$' "$d/follow.log" || fail "end line missing"
wait
grep -q '^piped-output' "$d/piped.log" || fail "the pipe lost output"

echo "follow all"
rlock logs > "$d/all.log" 2>&1 &
logs=$!
until_true grep -q 'no jobs are running' "$d/all.log"
rlock run -- sh -c 'echo first-job' 2>&1 | cat > /dev/null
rlock run -- sh -c 'echo second-job' > "$d/job.log" 2>&1
until_true grep -q '  second-job$' "$d/all.log"
grep -q '  first-job$' "$d/all.log" || fail "the short piped job is missing"
kill -INT "$logs"
wait "$logs" || fail "Ctrl-C should exit 0"

echo "piped exit code"
code=0
(set -o pipefail; rlock run -- sh -c 'exit 7' 2>&1 | cat > /dev/null) || code=$?
test "$code" = 7 || fail "exit code $code, want 7"

echo "reader closes early"
timeout 20 bash -c 'rlock run -- yes rlock-smoke-marker | head -n1 > /dev/null' || fail "did not finish"
is_free || fail "the lock was not freed"
if pgrep -f 'yes rlock-smoke-marker' > /dev/null; then fail "the job is still running"; fi
timeout 20 bash -c 'rlock run -- yes rlock-smoke-marker 2>&1 | head -n1 > /dev/null' || fail "did not finish with 2>&1"
is_free || fail "the lock was not freed with 2>&1"

echo "reader closes while queued"
rlock run -- sleep 3 > "$d/job.log" 2>&1 &
holder=$!
until_true is_held
timeout 20 bash -c "rlock run -- touch '$d/ran' 2>&1 | head -n1 > /dev/null" || fail "did not return"
wait "$holder"
sleep 1
test ! -e "$d/ran" || fail "a job ran although its reader was gone"

echo "background process holds the pipe"
piped_to "$d/bg.log" rlock run -- sh -c 'echo bg-output; (sleep 6; echo bg-late) &'
until_true grep -q '^bg-output' "$d/bg.log"
until_true is_free
grep -q '^bg-late' "$d/bg.log" && fail "the lock was only freed once the pipe closed"
started=$SECONDS
while kill -0 "$(cat "$d/pid")" 2> /dev/null; do
    test $((SECONDS - started)) -lt 3 || fail "rlock run waited for the background process"
    sleep 0.1
done
wait
grep -q '^bg-late' "$d/bg.log" || fail "the background process lost its output"

echo "a signal ends a piped job at once"
rm -f "$d/code"
{ rlock run -- sh -c 'echo term-output; sleep 8; echo term-end' 2>&1 & echo $! > "$d/pid"; code=0; wait $! || code=$?; echo $code > "$d/code"; } | cat > "$d/term.log" &
until_true grep -q '^term-output' "$d/term.log"
kill -TERM "$(cat "$d/pid")"
started=$SECONDS
until_true test -s "$d/code"
test $((SECONDS - started)) -lt 3 || fail "the signal did not end rlock run"
test "$(cat "$d/code")" != 0 || fail "a terminated job reported success"
wait

echo "nested run in a job that skipped the lock"
for _ in 1 2 3 4 5; do
    printf '{"start":"%s","project":"src","command":"rlock run -- echo inner-line; sleep 2","outcome":"ok","run_ms":100,"peak_mem_bytes":1048576}\n' \
        "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
done >> "$d/local/history/$(date +%F).jsonl"
rlock logs > "$d/nested.log" 2>&1 &
logs=$!
until_true grep -q 'no jobs are running' "$d/nested.log"
rlock run -- sh -c 'rlock run -- echo inner-line; sleep 2' 2>&1 | cat > "$d/job.log"
grep -q 'running now without waiting' "$d/job.log" || fail "the outer job did not skip the lock"
until_true grep -q '  ended  exit 0$' "$d/nested.log"
sleep 1
kill -INT "$logs"
wait "$logs" || true
test "$(grep -c '  inner-line$' "$d/nested.log")" = 1 || fail "the nested run was listed separately"

echo "unknown pid"
code=0
rlock logs 999999 > "$d/unknown.log" 2>&1 || code=$?
test "$code" = 1 || fail "exit code $code, want 1"
grep -q 'no job with pid 999999' "$d/unknown.log" || fail "message missing"

echo "piped job on the PC"
printf '%s\n' "{\"host\":\"fixture\",\"projects\":{\"$d/src\":{}}}" > "$d/remote.json"
piped_to "$d/pc.log" rlock run -target pc -- sh -c 'echo pc-output; sleep 3'
until_true grep -q '^pc-output' "$d/pc.log"
follow "$(cat "$d/pid")"
grep -q '  pc-output$' "$d/follow.log" || fail "PC output missing"
grep -q '  ended  exit 0$' "$d/follow.log" || fail "PC end line missing"
wait

echo PASS
