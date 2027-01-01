. "$(dirname "$0")/fixture.sh"
printf '%s\n' "{\"host\":\"fixture\",\"projects\":{\"$d/src\":{}}}" > "$d/remote.json"
reading() { echo "$1" | HOME="$d/pc" rlock temperature; }
where='test -n "${RLOCK_WORKER:-}" && echo on the PC || echo on this machine'

reading 'free 2781184'
rlock run -- sh -c "$where" > "$d/out" 2> "$d/err"
cat "$d/err"
grep -qx 'on this machine' "$d/out"
grep -q 'the Windows drive of this PC has only 2.7 MB free' "$d/err"
code=0
rlock run -target pc -- true 2> "$d/err" || code=$?
test "$code" = 125
test -z "$(ls "$d/pc/.cache/rlock/jobs" 2>/dev/null)"

reading 'free 50000000000'
rlock run -- sh -c "$where" 2> "$d/err" | grep -qx 'on the PC'

reading 'free 2781184'
touch -t 202001010000 "$d/pc/.cache/rlock/windows-free"
rlock run -- sh -c "$where" 2> "$d/err" | grep -qx 'on the PC'
echo "Windows drive checks passed"
