. "$(dirname "$0")/fixture.sh"
printf '%s\n' "{\"host\":\"fixture\",\"projects\":{\"$d/src\":{}}}" > "$d/remote.json"
jobs="$d/pc/.cache/rlock/jobs"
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
    echo "never happened: $*"; tail -n 20 "$d"/*-err; return 1
}
queued() { RLOCK_DIR="$d/pc/state" rlock status | grep -q '#1 waiting'; }

rlock run -target pc -- sh -c 'echo first; until test -e $FIXTURE/release; do sleep 0.1; done; echo last; exit 5' > "$d/running-out" 2> "$d/running-err" &
running=$!
until_true grep -qx first "$d/running-out"
rlock run -target pc -- sh -c 'echo had my turn' > "$d/waiting-out" 2> "$d/waiting-err" &
waiting=$!
until_true queued

for f in "$jobs"/*/pid; do kill -STOP -- "-$(cat "$f")"; done
touch "$d/cut"
sleep 40
rm "$d/cut"
for f in "$jobs"/*/pid; do kill -CONT -- "-$(cat "$f")"; done
until_true grep -q 'connected to fixture again' "$d/running-err"
until_true grep -q 'connected to fixture again' "$d/waiting-err"
touch "$d/release"
code=0
wait "$running" || code=$?
test "$code" = 5
test "$(cat "$d/running-out")" = "$(printf 'first\nlast')"
wait "$waiting"
grep -qx 'had my turn' "$d/waiting-out"
echo "Standstill checks passed"
