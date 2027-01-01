set -euo pipefail
bin=$(cd "$(dirname "$0")" && pwd)
temp=$(mktemp -d)
trap 'rm -rf "$temp"' EXIT
cd "$temp"
temp=$(pwd -P)
cd "$temp"
export HOME="$temp" RLOCK_SOURCE="$PWD/source" RLOCK_COMMIT=abc1234 RLOCK_BRANCH=feature/metadata
mkdir -p "$RLOCK_SOURCE/web"
cd "$RLOCK_SOURCE/web"
test "$("$bin/git" rev-parse --short HEAD)" = "$RLOCK_COMMIT"
test "$("$bin/git" rev-parse --abbrev-ref HEAD)" = "$RLOCK_BRANCH"
test "$("$bin/git" --version)" = "$(/usr/bin/git --version)"
export RLOCK_MONOCART_PROJECT=fixture
cat > "$temp/run" <<'RUN'
#!/bin/sh
set -eu
if [ "$ACTION" = abort ]; then exit 18; fi
if [ "$ACTION" = first ]; then
  test ! -e monocart-report/chromium/index.json
else
  python3 -c 'import json; data=json.load(open("monocart-report/chromium/index.json")); assert data["summary"]["tests"]["value"] == 7 and "rows" not in data'
fi
mkdir -p monocart-report/chromium
echo '{"date":'$(date +%s)'000,"duration":100,"summary":{"tests":{"value":7}},"rows":["sensitive"]}' >monocart-report/chromium/index.json
exit 17
RUN
chmod +x "$temp/run"
run_report() {
    ACTION="$1" python3 - "$bin/npx" "$temp/run" <<'PY'
import runpy, sys
main = runpy.run_path(sys.argv[1])["main"]
main.__globals__.update(NPX=sys.argv[2], ARGS=["playwright", "test"])
sys.exit(main())
PY
}
cache="$HOME/.cache/rlock/monocart/fixture/chromium.json"
for action in first repeat abort; do
    export RLOCK_SOURCE="$temp/source-$action"
    mkdir -p "$RLOCK_SOURCE/web"
    cd "$RLOCK_SOURCE/web"
    code=0
    run_report "$action" || code=$?
    if [ "$action" = abort ]; then
        test "$code" = 18
        test ! -e monocart-report/chromium/index.json
    else
        test "$code" = 17
        test -f monocart-report/chromium/index.json
    fi
    test -s "$cache"
    if grep -q sensitive "$cache"; then exit 1; fi
done
echo "Report checks passed"
