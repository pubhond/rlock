. "$(dirname "$0")/fixture.sh"
printf '%s\n' "{\"host\":\"fixture\",\"projects\":{\"$d/src\":{}}}" > "$d/remote.json"
jobs="$d/pc/.cache/rlock/jobs"
on_pc() { RLOCK_DIR="$d/pc/state" rlock status; }
wait_for() {
    for _ in $(seq "$1"); do
        if "${@:2}" > /dev/null 2>&1; then return 0; fi
        sleep 0.5
    done
    echo "never happened: ${*:2}"; on_pc; ls "$jobs"; return 1
}
queued() { on_pc | grep -q '#1 waiting'; }
left_alone() { [ "$(ls "$jobs" | sort)" = "$kept" ]; }

old=0123456789abcdef0123456789abcdef
HOME="$d/pc" rlock worker prepare "$old" > /dev/null
echo '{"Args":["sh","-c","sleep 45; echo old client finished"],"Cwd":"src","Resource":"old","Wait":60000000000}' |
    HOME="$d/pc" RLOCK_DIR="$d/pc/state" rlock worker start "$old"
rlock run -target pc -resource patient -- sh -c 'sleep 45; echo caller waited' > "$d/patient" 2>&1 &
patient=$!
wait_for 20 grep -q dispatching "$d/patient"
kept=$(ls "$jobs" | sort)

rlock run -target pc -- sh -c 'echo x > "$FIXTURE/started"; sleep 74; echo x > "$FIXTURE/late"' > "$d/running" 2>&1 &
running=$!
wait_for 20 test -e "$d/started"
rlock run -target pc -resource patient -- sh -c 'echo x > "$FIXTURE/late"' > "$d/waiting" 2>&1 &
waiting=$!
wait_for 20 queued
kill -KILL "$running" "$waiting"
wait_for 90 left_alone
never pgrep -f '^sleep 74$'
on_pc | grep -q 'heavy: free'
test ! -e "$d/late"
test "$(grep -c '"outcome":"interrupted"' "$d"/pc/state/history/*.jsonl)" = 2

wait "$patient"
grep -qx 'caller waited' "$d/patient"
wait_for 30 test -e "$jobs/$old/result"
grep -qx 'old client finished' "$jobs/$old/stdout"
echo "Abandoned job checks passed"
