. "$(dirname "$0")/fixture.sh"
printf '%s\n' "{\"host\":\"fixture\",\"projects\":{\"$d/src\":{}}}" > "$d/remote.json"
on_pc() { RLOCK_DIR="$d/pc/state" rlock status; }
mv "$d/bin/ssh" "$d/bin/ssh-up"
cat > "$d/bin/ssh" <<'UP'
#!/bin/bash
if [ -e "$FIXTURE/cut" ]; then echo "ssh: no route" >&2; exit 255; fi
case " $* " in *" attend "*) ;; *) exec ssh-up "$@" ;; esac
exec 3<&0
ssh-up "$@" <&3 &
up=$!
while kill -0 $up 2>/dev/null; do
    if [ -e "$FIXTURE/cut" ]; then
        kill -KILL $up 2>/dev/null
        wait $up 2>/dev/null
        exit 255
    fi
    sleep 0.05
done
wait $up
UP
chmod +x "$d/bin/ssh"
until_true() {
    for _ in $(seq 200); do
        if "$@" > /dev/null 2>&1; then return 0; fi
        sleep 0.1
    done
    echo "never happened: $*"; on_pc; tail -n 20 "$d"/*-err; return 1
}
cut_off() { touch "$d/cut"; sleep "$1"; rm "$d/cut"; }
queued() { on_pc | grep -q '#1 waiting'; }

cat > "$d/src/count.sh" <<'JOB'
for i in $(seq 60); do echo "out $i"; echo "err $i" >&2; sleep 0.1; done
exit 17
JOB
rlock run -target pc -- sh count.sh > "$d/count-out" 2> "$d/count-err" &
count=$!
until_true grep -qx 'out 10' "$d/count-out"
cut_off 3
code=0
wait "$count" || code=$?
test "$code" = 17
test "$(grep '^out' "$d/count-out")" = "$(seq 60 | sed 's/^/out /')"
test "$(grep '^err' "$d/count-err")" = "$(seq 60 | sed 's/^/err /')"
grep -q 'lost the connection to fixture' "$d/count-err"
grep -q 'connected to fixture again' "$d/count-err"

rlock run -target pc -- sh -c 'echo held; until test -e $FIXTURE/release; do sleep 0.1; done' > "$d/holder-out" 2> "$d/holder-err" &
until_true grep -qx held "$d/holder-out"
rlock run -target pc -- sh -c 'echo had my turn' > "$d/waiting-out" 2> "$d/waiting-err" &
until_true queued
cut_off 3
until_true grep -q 'connected to fixture again' "$d/waiting-err"
on_pc | grep -q '#1 waiting'
touch "$d/release"
wait
grep -qx 'had my turn' "$d/waiting-out"
test "$(grep -c '^held$' "$d/holder-out")" = 1

rlock run -target pc -- sh -c 'echo first; sleep 2; echo last; exit 5' > "$d/short-out" 2> "$d/short-err" &
short=$!
until_true grep -qx first "$d/short-out"
cut_off 5
code=0
wait "$short" || code=$?
test "$code" = 5
test "$(cat "$d/short-out")" = "$(printf 'first\nlast')"
on_pc | grep -qx 'heavy: free'
echo "Reconnect checks passed"
