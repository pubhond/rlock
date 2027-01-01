test -r /proc/stat || { echo "This check needs Linux"; exit 1; }
unset RLOCK_HELD RLOCK_WORKER RLOCK_JOBS
. "$(dirname "$0")/fixture.sh"
git init -q "$d/other"
git -C "$d/other" -c user.name=Test -c user.email=test@example.org -c commit.gpgsign=false commit --allow-empty -qm fixture
printf '%s\n' "{\"host\":\"fixture\",\"projects\":{\"$d/src\":{\"worktrees\":true},\"$d/other\":{}}}" > "$d/remote.json"
setting() { printf '{"*":{"RLOCK_CPUS":"0-7","PLACE":"first"%s}%s}\n' "$1" "${2:-}" > "$d/pc/.config/rlock/worker.json"; }
on_pc() { RLOCK_DIR="$d/pc/state" rlock status; }
send() { (cd "$d/$1" && exec rlock run -target pc -- sh -c "touch \$FIXTURE/$2-started; until test -e \$FIXTURE/$2-end; do sleep 0.1; done") > "$d/$2-out" 2>&1 & }
until_there() {
    for _ in $(seq "$2"); do
        if test -e "$d/$1"; then return 0; fi
        sleep 0.1
    done
    echo "never saw: $1"; on_pc; uptime; return 1
}

setting ',"RLOCK_JOBS":"2"'
send src first
until_there first-started 200
send src same
send other second
until_there second-started 3000
on_pc
on_pc | grep -q '^heavy: HELD by src'
on_pc | grep -q '^  also running for .*: other'
on_pc | grep -q '^  #1 waiting .*: src'
sleep 3
grep -q 'running next to another run, because this machine has room for both' "$d/second-out"
test ! -e "$d/same-started"
touch "$d/first-end"
until_there same-started 200
touch "$d/same-end" "$d/second-end"
wait
on_pc | grep -qx 'heavy: free'

setting ''
rm "$d"/*-end "$d"/*-started
send src first
until_there first-started 200
send other second
sleep 15
test ! -e "$d/second-started"
touch "$d/first-end"
until_there second-started 200
touch "$d/second-end"
wait

for w in tests script more; do git -C "$d/src" worktree add -q "$d/$w"; done
cat > "$d/bin/go" <<'GO'
#!/bin/sh
name=${2#./}
echo "$PLACE $TMPDIR" > "$FIXTURE/$name-place"
touch "$FIXTURE/$name-started"
until test -e "$FIXTURE/$name-end"; do sleep 0.1; done
GO
chmod +x "$d/bin/go"
gotest() { (cd "$d/$1" && exec rlock run -target pc -- go test "./$2" ./...) > "$d/$2-out" 2>&1 & }
govet() { (cd "$d/$1" && exec rlock run -target pc -- go vet "./$2" ./...) > "$d/$2-out" 2>&1 & }

rm "$d"/*-end "$d"/*-started
setting ',"RLOCK_JOBS":"2"'
touch "$d/known-end"
gotest tests known
wait
grep -q '^first ' "$d/known-place"
send src first
until_there first-started 200
gotest tests known2
sleep 15
test ! -e "$d/known2-started"
touch "$d/known2-end" "$d/first-end"
wait

rm "$d"/*-end "$d"/*-started
setting ',"RLOCK_JOBS":"2"' ',"src:second":{"PLACE":"second"}'
send src first
until_there first-started 200
send src same
gotest src second
send script script
until_there second-started 3000
on_pc
on_pc | grep -q '^heavy: HELD by src '
on_pc | grep -q '^  also running for .*: src '
grep -q '^second ' "$d/second-place"
own=$(cut -d' ' -f2 "$d/second-place")
test "$own" != "$(cut -d' ' -f2 "$d/known-place")"
test -d "$own"
sleep 5
test ! -e "$d/same-started"
test ! -e "$d/script-started"
touch "$d/first-end" "$d/same-end"
until_there script-started 200
test ! -e "$d/second-end"
touch "$d/script-end" "$d/second-end"
wait
test ! -e "$own"
on_pc | grep -qx 'heavy: free'

rm "$d"/*-end "$d"/*-started
setting ',"RLOCK_JOBS":"3"' ',"src:second":{"PLACE":"second"},"src:third":{"PLACE":"third"}'
send src base
until_there base-started 200
for name in two three four; do
    printf 'cd "$(dirname "$0")"\nshow() { "$@" 2>&1 | tail -5; }\nshow go test ./%s ./...\n' "$name" > "$d/tests/$name.sh"
    (cd "$d/tests" && exec rlock run -target pc -- bash "$name.sh") > "$d/$name-out" 2>&1 &
    sleep 1
done
until_there two-started 3000
until_there three-started 3000
on_pc
test "$(cat "$d/two-place" "$d/three-place" | cut -d' ' -f1 | sort | tr '\n' ' ')" = 'second third '
sleep 5
test ! -e "$d/four-started"
touch "$d/base-end"
until_there four-started 3000
grep -q '^first ' "$d/four-place"
touch "$d/two-end" "$d/three-end" "$d/four-end"
wait
on_pc | grep -qx 'heavy: free'

rm "$d"/*-end "$d"/*-started
setting ',"RLOCK_JOBS":"2"' ',"src:second":{"PLACE":"second"}'
printf '{"start":"%s","project":"src","command":"go test ./busy ./...","outcome":"ok","run_ms":60000,"user_cpu_ms":%s,"peak_mem_bytes":1000000}\n' "$(date +%Y-%m-%dT%H:%M:%S%:z)" "$(($(nproc) * 60000))" >> "$d/pc/state/history/$(date +%F).jsonl"
send src first
until_there first-started 200
gotest tests busy
sleep 15
test ! -e "$d/busy-started"
touch "$d/busy-end" "$d/first-end"
wait

rm "$d"/*-end "$d"/*-started
setting ',"RLOCK_JOBS":"3"' ',"src:second":{}'
touch "$d/vetted-end"
govet tests vetted
wait
send src holder
until_there holder-started 200
send more script
sleep 1
govet tests second
gotest script third
until_there second-started 3000
until_there third-started 3000
on_pc
on_pc | grep -q '^heavy: HELD by src '
test "$(on_pc | grep -cE '^  also running for .*: src \[(tests|script)\]')" = 2
grep -q '^first ' "$d/second-place"
grep -q '^first ' "$d/third-place"
test "$(cut -d' ' -f2 "$d/second-place")" != "$(cut -d' ' -f2 "$d/third-place")"
gap=$(($(stat -c %Y "$d/second-started") - $(stat -c %Y "$d/third-started")))
test "${gap#-}" -ge 9
test ! -e "$d/script-started"
touch "$d/holder-end"
until_there script-started 200
touch "$d/script-end" "$d/second-end" "$d/third-end"
wait
on_pc | grep -qx 'heavy: free'

setting ',"RLOCK_JOBS":"two"'
code=0
rlock run -target pc -- true > "$d/out" 2> "$d/err" || code=$?
grep -q 'RLOCK_JOBS must be a whole number above 0, not "two"' "$d/err"
test "$code" != 0
echo "Side by side checks passed"
