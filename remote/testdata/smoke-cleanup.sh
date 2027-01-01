. "$(dirname "$0")/fixture.sh"
printf '%s\n' "{\"host\":\"fixture\",\"projects\":{\"$d/src\":{}}}" > "$d/remote.json"
cat > "$d/bin/docker" <<'SH'
#!/bin/sh
echo "$@" >> "$FIXTURE/docker"
SH
chmod +x "$d/bin/docker"
jobs="$d/pc/.cache/rlock/jobs"
log="$d/pc/state/cleanup.log"
old=0123456789abcdef0123456789abcdef
leave_behind() {
    mkdir -p "$jobs/$old"
    echo '{}' > "$jobs/$old/result"
    touch -t 202001010000 "$jobs/$old/result" "$jobs/$old"
}
settle() {
    for _ in $(seq 50); do
        "$@" && return 0
        sleep 0.1
    done
    return 1
}
leave_behind
rlock run -target pc -- true
sleep 1
test -d "$jobs/$old"
test ! -e "$log"
HOME="$d/pc" rlock cleanup | grep -q "would remove job folder $old"
test -d "$jobs/$old"
python3 - "$d/pc/.config/rlock/worker.json" <<'PY'
import json
import sys
settings = json.load(open(sys.argv[1]))
settings["*"]["RLOCK_CLEANUP"] = "daily"
json.dump(settings, open(sys.argv[1], "w"))
PY
rlock run -target pc -- true
settle grep -qs 'cleanup done' "$log"
test ! -e "$jobs/$old"
grep -q "removed job folder $old" "$log"
leave_behind
rlock run -target pc -- true
sleep 1
test -d "$jobs/$old"
test "$(grep -c 'cleanup done' "$log")" = 1
HOME="$d/pc" rlock cleanup -apply | grep -q "removed job folder $old"
test ! -e "$jobs/$old"
mkdir "$d/other"
never env HOME="$d/other" rlock cleanup -apply 2> "$d/err"
grep -q 'runs no jobs for others' "$d/err"
never grep -qE 'rm|prune' "$d/docker"
echo "Remote cleanup checks passed"
