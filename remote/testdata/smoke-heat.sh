. "$(dirname "$0")/fixture.sh"
printf '%s\n' "{\"host\":\"fixture\",\"projects\":{\"$d/src\":{}}}" > "$d/remote.json"
printf '{"*":{"RLOCK_CPUS":"0-7","RLOCK_HOT_CPUS":"0-5"}}\n' > "$d/pc/.config/rlock/worker.json"
reading() { echo "$1" | HOME="$d/pc" rlock temperature; }

reading 91
rlock run -target pc -- sh -c 'for _ in $(seq 60); do sleep 0.5; test ! -e "$FIXTURE/enough" || exit 0; done; exit 9' > "$d/out" 2> "$d/err" &
run=$!
until grep -q 'at 91 °C, so this run only uses threads 0-5 until it is below 80 °C' "$d/err"; do sleep 0.2; done
sort -u "$d/pinned" | grep -qx 0-5
reading 85
sleep 6
never grep -q 'cooled' "$d/err"
reading 79
until grep -q 'has cooled to 79 °C, so this run uses threads 0-7 again' "$d/err"; do sleep 0.2; done
touch "$d/enough"
wait "$run"
cat "$d/err"
test "$(uniq "$d/pinned" | tr '\n' ' ')" = '0-5 0-7 '

printf '{"*":{"RLOCK_CPUS":"0-7"}}\n' > "$d/pc/.config/rlock/worker.json"
reading 95
rlock run -target pc -- sleep 1 2> "$d/err"
never grep -q '°C' "$d/err"
echo "Cooling checks passed"
