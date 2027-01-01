# Run from repo root with bash on Linux. OLD is an earlier rlock, by default the installed one.
# Runs of both versions wait in one queue: they never overlap and none is lost. If the old one does not know turns
# between agents, all go in order of arrival.
set -euo pipefail
unset RLOCK_HELD RLOCK_WORKER RLOCK_JOBS PASEO_AGENT_ID CLAUDE_CODE_SESSION_ID CODEX_THREAD_ID
old="${OLD:-$(command -v rlock)}"
. "$(dirname "$0")/fixture.sh"
new="$d/bin/rlock"
trap 'kill $(jobs -p) 2> /dev/null || true; wait; rm -rf "$d"' EXIT
printf 'echo "start $1" >> %s/log; sleep 0.3; echo "end $1" >> %s/log\n' "$d" "$d" > "$d/job.sh"
hold() {
    rm -f "$d/end"
    PASEO_AGENT_ID=a "$1" run -target local -- sh -c "touch $d/holding; until test -e $d/end; do sleep 0.1; done" 2> /dev/null &
    until test -e "$d/holding"; do sleep 0.05; done
    rm "$d/holding"
    n=0
}
add() {
    PASEO_AGENT_ID="$2" "$1" run -target local -- sh "$d/job.sh" "$3" 2> "$d/$3-out" &
    n=$((n + 1))
    until test "$(ls "$d/local/heavy/queue" | wc -l)" = $n; do sleep 0.05; done
}
check() {
    touch "$d/end"
    wait
    order=$(sed -n 's/^start //p' "$d/log" | xargs)
    test "$order" = "$1" || { echo "order: $order, want: $1"; exit 1; }
    awk '{ if ((NR % 2) != ($1 == "start") || NR % 2 == 0 && $2 != last) exit 1; last = $2 }' "$d/log" || { echo "two ran at once"; cat "$d/log"; exit 1; }
    rm "$d/log"
}

want="a1 old1 a2 b1 old2 c1" gap=
"$old" run -h > "$d/help" 2>&1 || true
if grep -q must-finish "$d/help"; then want="a1 b1 c1 old1 old2 a2" gap=passed; fi

printf '{"jobs":3,"fair":true}\n' > "$d/config.json"
for holder in "$old" "$new"; do
    hold "$holder"
    add "$new" a a1; add "$old" a old1; add "$new" a a2; add "$new" b b1; add "$old" b old2; add "$new" c c1
    for v in "$old" "$new"; do
        "$v" status > "$d/status"
        test "$(grep -c '#[1-6] waiting' "$d/status")" = 6 || { cat "$d/status"; exit 1; }
    done
    for _ in $(seq 50); do
        "$new" status > "$d/status"
        if grep -q 'because another run of the same project' "$d/status"; then break; fi
        sleep 0.1
    done
    grep -q 'because another run of the same project' "$d/status"
    check "$want"
done

# With only new runs waiting, agents take turns.
hold "$new"
add "$new" a a1; add "$new" a a2; add "$new" a a3; add "$new" b b1; add "$new" b b2
check "a1 b1 a2 b2 a3"
# A run that wants the machine to itself has waited for 40 minutes. A new run that ends in time passes it. A longer one
# does not, and neither does one of a version that is too old to know this. Its ticket is written by hand, so that the
# test takes seconds.
for r in one two three; do git init -q "$d/$r"; done
(cd "$d/one" && exec "$new" run -target local -needs cores=1,mem=100m,time=1h -- sh -c "touch $d/holding; until test -e $d/gap-end; do sleep 0.1; done") 2> /dev/null &
until test -e "$d/holding"; do sleep 0.05; done
name="$(date -d '-40 min' +%s%N)-1"
ticket="$d/local/heavy/queue/$(printf '%020d-1' "${name%-1}")"
printf '{"project":"timing","command":"timing","pid":1,"since":"%s","alone":true,"fair":true}' "$(date -u -d '-40 min' +%Y-%m-%dT%H:%M:%SZ)" > "$d/ticket"
(exec 9< "$d/ticket"; /usr/bin/flock 9; mv "$d/ticket" "$ticket"; until test -e "$d/gap-end"; do sleep 0.1; done; rm -f "$ticket") &
until test -e "$ticket"; do sleep 0.05; done
try() { (cd "$d/$2" && exec "$1" run -target local -wait 16s -needs "cores=1,mem=100m,time=$3" -- echo passed) 2> "$d/$4-err" > "$d/$4-gap" & }
try "$new" two 1m short; short=$!
try "$new" three 50m long; long=$!
try "$old" three 1m old; oldrun=$!
wait $short $long $oldrun || true
test "$(cat "$d/short-gap")" = passed || { cat "$d/short-err"; exit 1; }
test ! -s "$d/long-gap" || { echo "a long run passed"; exit 1; }
test "$(cat "$d/old-gap")" = "$gap" || { echo "the old version: $(cat "$d/old-gap"), want: $gap"; cat "$d/old-err"; exit 1; }
grep -q 'it comes after timing' "$d/long-err"
touch "$d/gap-end"
wait
for left in queue beside why; do test -z "$(ls -A "$d/local/heavy/$left")"; done
echo ok
