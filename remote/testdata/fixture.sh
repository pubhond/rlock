set -eu
unset CLAUDE_PID CODEX_THREAD_ID
d="$(mktemp -d)"
d="$(cd "$d" && pwd -P)"
trap 'rm -rf "$d"' EXIT
never() {
    if "$@"; then echo "should have failed: $*" >&2; return 1; fi
}
GOBIN="$d/bin" go install .
mkdir -p "$d"/{bin,pc/.config/rlock,src/api,local}
printf '%s\n' '{"*":{"RLOCK_CPUS":"0-3","TEST_ORIGIN":"all"},"src":{"TEST_ORIGIN":"pc"}}' > "$d/pc/.config/rlock/worker.json"
export FIXTURE="$d" RLOCK_CONFIG="$d/config.json" RLOCK_DIR="$d/local" PATH="$d/bin:$PATH"
# The scripts try the optional parts, so switch them on.
echo '{"features":{"downloads":true,"datasets":true,"containers":true,"gpu":true,"detach":true}}' > "$d/config.json"
cat > "$d/bin/ssh" <<'SH'
#!/bin/bash
set -eu
while [[ "$1" != fixture ]]; do shift; done
shift
export HOME="$FIXTURE/pc" RLOCK_CONFIG="$FIXTURE/pc/config.json" RLOCK_DIR="$FIXTURE/pc/state"
cd "$HOME"
if [[ "$1" = rlock && "$3" = prepare && -f "$FIXTURE/down" ]]; then exit 255; fi
if [[ "$1" = rlock && "$3" = start && -f "$FIXTURE/drop" ]]; then "$@"; exit 255; fi
if [[ "$1" = rlock && "$3" = result && -f "$FIXTURE/drop" ]]; then exit 255; fi
if [[ "$1" = rlock ]]; then exec sh -c "exec $*"; fi
exec sh -c "$*"
SH
cat > "$d/bin/flock" <<'SH'
#!/bin/sh
while [ "${1#-}" != "$1" ]; do
    [ "$1" = -E ] && shift
    shift
done
shift
exec "$@"
SH
cat > "$d/bin/taskset" <<'SH'
#!/bin/sh
if [ "$1" = -a ]; then echo "$3" >> "$FIXTURE/pinned"; exit; fi
echo "$2" >> "$FIXTURE/cpus"
shift 2
exec "$@"
SH
chmod +x "$d/bin/ssh" "$d/bin/flock" "$d/bin/taskset"
export TMPDIR="$d/tmp"
mkdir "$TMPDIR"
cd "$d/src"
git init -q -b feature/report-check
git -c user.name=Test -c user.email=test@example.org -c commit.gpgsign=false commit --allow-empty -qm fixture
export EXPECTED_REVISION
EXPECTED_REVISION=$(git rev-parse --short HEAD)
printf 'dirty\n' > api/input
