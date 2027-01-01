. "$(dirname "$0")/fixture.sh"
printf '%s\n' "{\"host\":\"fixture\",\"projects\":{\"$d/src\":{}}}" > "$d/remote.json"
cat > where.sh <<'SH'
echo "ran on ${TEST_ORIGIN:-mac}"
SH
until_grep() {
    for _ in $(seq 100); do
        if "${@:2}" 2>&1 | grep -q "$1"; then return 0; fi
        sleep 0.1
    done
    echo "never saw: $1"; "${@:2}"; return 1
}
on_pc() { RLOCK_DIR="$d/pc/state" rlock status; }
hold() {
    touch "$d/hold-$1"
    mkdir -p "$2/heavy"
    python3 - "$2/heavy/lock" "$d/hold-$1" <<'PY' &
import fcntl, os, sys, time
lock = open(sys.argv[1], "a")
fcntl.flock(lock, fcntl.LOCK_EX)
while os.path.exists(sys.argv[2]):
    time.sleep(0.1)
PY
}
rlock run -wait 20s -- sh where.sh > "$d/out" 2> "$d/err" || { cat "$d/err"; exit 1; }
grep -qx 'ran on pc' "$d/out"

hold pc "$d/pc/state"
until_grep 'heavy: HELD' on_pc
rlock run -wait 20s -- sh where.sh > "$d/out" 2> "$d/err" || { cat "$d/err"; exit 1; }
cat "$d/err"
grep -qx 'ran on mac' "$d/out"
grep -q 'fixture is busy (0 waiting there)' "$d/err"

rlock run -target pc -- sh where.sh > "$d/pinned" 2>&1 &
pinned=$!
until_grep '#1 waiting' on_pc

hold mac "$d/local"
until_grep 'heavy: HELD' rlock status
rlock run -- sh where.sh > "$d/second" 2>&1 &
second=$!
until_grep '#1 waiting' rlock status
rlock run -- sh where.sh > "$d/third" 2>&1 &
third=$!
until_grep '#2 waiting' on_pc
if rlock status | grep -q '#2 waiting'; then exit 1; fi

rm "$d/hold-mac" "$d/hold-pc"
wait "$pinned" "$second" "$third"
grep -qx 'ran on pc' "$d/pinned"
grep -qx 'ran on mac' "$d/second"
grep -qx 'ran on pc' "$d/third"
wait
echo "Overflow checks passed"
