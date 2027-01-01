. "$(dirname "$0")/fixture.sh"
cat > "$d/remote.json" <<JSON
{"host":"fixture","projects":{"$d/src":{"auto":[{"dir":"api","args":["sh","test.sh"]}],"artifacts":["api/report"]}}}
JSON
cd api
CALLER_NICE=$(ps -o ni= -p $$)
export CALLER_NICE
cat >test.sh <<'SH'
set -eu
cat input
priority=$(ps -o ni= -p $$)
echo "nice=$priority caller=$CALLER_NICE" >&2
if [ "${TEST_ORIGIN:-}" = pc ]; then
    test "$priority" -gt "$CALLER_NICE"
    test "$RLOCK_COMMIT" = "$EXPECTED_REVISION"
    test "$RLOCK_BRANCH" = feature/report-check
    test "$RLOCK_SOURCE/api" -ef .
    test ! -e ../.git
else
    test "$priority" -eq "$CALLER_NICE"
fi
echo "compiler diagnostic" >&2
echo "origin=${TEST_ORIGIN:-mac}" >&2
echo x >> "$FIXTURE/executions"
printf %s "$HOME" >report
exit 17
SH
set +e
rlock run -- sh test.sh >"$d/out" 2>"$d/err"
code=$?
set -e
test "$code" = 17
test "$(cat "$d/out")" = dirty
grep -q 'compiler diagnostic' "$d/err"
grep -q 'origin=pc' "$d/err"
grep -q 'compiler diagnostic' ../.rlock-artifacts/*/run.log
grep -q 'dirty' ../.rlock-artifacts/*/run.log
grep -q '"exit_code":17' ../.rlock-artifacts/*/result.json
test "$(cat ../.rlock-artifacts/*/api/report)" = "$d/pc"
test ! -e report
rlock history -json | grep '"host":"fixture"'
test "$(cat "$d/cpus")" = 0-3
touch "$d/down"
set +e
rlock run -- sh test.sh
code=$?
set -e
test "$code" = 17
test -e report
mv "$d/down" "$d/drop"
set +e
rlock run -- sh test.sh
code=$?
set -e
test "$code" = 125
sleep 1
test "$(wc -l < "$d/executions" | tr -d ' ')" = 3
rm "$d/drop"
cd "$d/src"
printf 'old\n' > golden
printf 'mine\n' > edited
git add -A
git -c user.name=Test -c user.email=test@example.org -c commit.gpgsign=false commit -qm files
mkdir "$d/scratch"
printf 'stale\n' > "$d/scratch/run.log"
cat > "$d/scratch/helper.sh" <<SH
echo "helper in \$(pwd)" >> $d/scratch/run.log
SH
cat > "$d/scratch/wrap.sh" <<SH
#!/bin/bash
R=$d/src; L=$d/scratch
cd \$R/api
echo "origin=\${TEST_ORIGIN:-mac}" > \$L/run.log
. $d/scratch/helper.sh
echo "flags=\$GOFLAGS in \$R" >> \$L/run.log
echo "see $d/src/api/input"
printf 'new\n' > ../golden
printf 'theirs\n' > ../edited
printf 'local edit\n' > "\$FIXTURE/src/edited"
touch $d/scratch/started
exit 3
SH
chmod +x "$d/scratch/wrap.sh"
python3 - "$d" <<'PY'
import json, sys
p = sys.argv[1] + "/remote.json"
c = json.load(open(p))
c["projects"][sys.argv[1] + "/src"]["forward_env"] = ["GOFLAGS"]
json.dump(c, open(p, "w"))
PY
cd "$d"
set +e
GOFLAGS=-trimpath rlock run -- "$d/scratch/wrap.sh" >"$d/out" 2>"$d/err"
code=$?
set -e
cat "$d/err"
test "$code" = 3
c="${d#/private}"
grep -q '^origin=pc$' "$d/scratch/run.log"
grep -q "^helper in $c/src/api$" "$d/scratch/run.log"
grep -q "^flags=-trimpath in $c/src$" "$d/scratch/run.log"
grep -q "^see $c/src/api/input$" "$d/out"
test -e "$d/scratch/started"
test "$(cat "$d/src/golden")" = new
grep -q '"command":"[^"]*/scratch/wrap.sh"' "$d"/pc/state/history/*.jsonl
test "$(cat "$d/src/edited")" = 'local edit'
test "$(cat "$d"/src/.rlock-artifacts/*/returned/src/edited)" = theirs
grep -q "cd \\\$R/api" "$d/scratch/wrap.sh"
git init -q "$d/second"
printf 'ignored-here\n' > "$d/second/.gitignore"
git -C "$d/second" add -A
git -C "$d/second" -c user.name=Test -c user.email=test@example.org -c commit.gpgsign=false commit -qm second
python3 - "$d" <<'PY'
import json, sys
p = sys.argv[1] + "/remote.json"
c = json.load(open(p))
c["projects"][sys.argv[1] + "/second"] = {}
json.dump(c, open(p, "w"))
PY
cat > "$d/scratch/generate.sh" <<SH
for at in $d/src/api $d/second; do
    mkdir -p \$at/generated/messages
    printf '*\\n' > \$at/generated/.gitignore
    seq 5100 | (cd \$at/generated/messages && xargs touch)
    echo made > \$at/made
    echo x > \$at/ignored-here
done
printf '*.log\\n' > $d/scratch/.gitignore
echo done > $d/scratch/generate.log
exit 4
SH
set +e
rlock run -- sh "$d/scratch/generate.sh" >"$d/out" 2>"$d/err"
code=$?
set -e
cat "$d/err"
test "$code" = 4
for at in "$d/src/api" "$d/second"; do
    test "$(cat "$at/made")" = made
    test ! -e "$at/generated"
done
test -e "$d/src/api/ignored-here"
test ! -e "$d/second/ignored-here"
test "$(cat "$d/scratch/generate.log")" = done
touch "$d/down"
python3 - "$d" <<'PY' &
import fcntl, os, sys, time
lock = open(sys.argv[1] + "/local/heavy/lock", "a")
fcntl.flock(lock, fcntl.LOCK_EX)
busy = sys.argv[1] + "/busy"
open(busy, "w").close()
while os.path.exists(busy):
    time.sleep(0.1)
PY
holder=$!
until [ -e "$d/busy" ]; do sleep 0.1; done
rlock run -- sh -c "cd $d/src/api && echo \"ran on \${TEST_ORIGIN:-mac}\" > $d/scratch/late.log" 2>"$d/err" &
waiter=$!
until grep -q 'is not reachable' "$d/err"; do sleep 0.1; done
rm "$d/down"
wait "$waiter"
grep -q 'is reachable again' "$d/err"
test "$(cat "$d/scratch/late.log")" = 'ran on pc'
rm "$d/busy"
wait "$holder"
echo "Remote execution checks passed"
