. "$(dirname "$0")/fixture.sh"
cat > "$d/bin/golangci-lint" <<'SH2'
#!/bin/sh
echo "$TMPDIR" >> "$FIXTURE/lint-temp"
test -d "$TMPDIR"
SH2
chmod +x "$d/bin/golangci-lint"
rlock run -target local -- sh -c "touch $d/held; while [ ! -f $d/enough ]; do sleep 0.1; done" > /dev/null 2>&1 &
holder=$!
for _ in $(seq 100); do [ -f "$d/held" ] && break; sleep 0.1; done
test -f "$d/held"

rlock run -target local -wait 2s -- golangci-lint run --build-tags=integration ./internal/store/... 2> "$d/err" || { cat "$d/err"; exit 1; }
grep -q 'running now without waiting' "$d/err"
own="$(cat "$d/lint-temp")"
[ "$own" != "$TMPDIR" ]
[ ! -e "$own" ]

if rlock run -target local -wait 2s -- golangci-lint run ./... 2> "$d/err"; then
    echo "a check of the whole project skipped the lock"; cat "$d/err"; exit 1
fi
grep -q 'gave up' "$d/err"
touch "$d/enough"
wait "$holder"
echo "Lint checks passed"
