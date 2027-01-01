# Run from repo root with bash. A fake Podman and nvidia-smi run on the fixture host.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
. "$here/fixture.sh"
if ! command -v rsync >/dev/null; then
    cp "$here/mlsync/rsync" "$d/bin/rsync"
fi
export FAKE_ENGINE="$d/engine" FAKE_GPU_DIR="$d/gpus"
mkdir -p "$FAKE_ENGINE/images" "$FAKE_GPU_DIR"
cp "$here/fake-engine.sh" "$d/bin/podman"
cp "$here/gpu/nvidia-smi" "$d/bin/nvidia-smi"
chmod +x "$d/bin/podman" "$d/bin/nvidia-smi"
card() { echo "0, GPU-a, Fake, 24000, $1, $((24000 - $1)), 0, 40, 50.0" > "$FAKE_GPU_DIR/gpus"; }
card 100
cat > "$d/remote.json" <<JSON
{"host":"fixture","ml_sync":true,"projects":{"$d/src":{}}}
JSON
echo '{"*":{"RLOCK_CONTAINER_ENGINE":"podman","RLOCK_IMAGE_ml":"localhost/team/ml:1"}}' > "$d/pc/.config/rlock/worker.json"
field() { sed -nE "s/.*\"$1\": *\"([^\"]+)\".*/\1/p"; }
submit() { rlock run -image ml -detach "$@" | field job_id; }
fail() { echo "FAILED: $1" >&2; cat "$FAKE_ENGINE/calls" >&2; exit 1; }
await_status() {
    for _ in {1..200}; do
        state=$(rlock job status "$1" -json | field status)
        if [[ $state == "$2" ]]; then return; fi
        sleep 0.1
    done
    rlock job status "$1" -json >&2
    fail "$1 is not $2"
}
gone() { [[ -z "$(ls "$FAKE_ENGINE/c" 2>/dev/null)" ]] || fail "a container is left"; }

echo "--- an attached container job returns its exit code and output"
code=0
rlock run -image ml -env GREETING=hello -- sh -c 'cat api/input; exit 3' > "$d/out" || code=$?
[[ $code = 3 ]] || fail "exit code $code"
grep -qx dirty "$d/out" || fail 'no output'
tr '\0' '\n' < "$FAKE_ENGINE/args" > "$d/args"
grep -qx -- '--env=GREETING=hello' "$d/args"
grep -qx -- '--workdir=/workspace' "$d/args"
grep -qE -- '^--volume=(.*/jobs/[a-f0-9]{32}/src):\1:rw$' "$d/args" || fail 'job paths do not work in the container'
grep -qx -- 'localhost/team/ml:1' "$d/args"
if grep -q -- '--device' "$d/args"; then fail "a job without -gpu got one"; fi
gone

echo "--- GPU jobs take turns, and a cancelled one leaves no container"
first=$(submit -gpu 1 -tag nightly -- sleep 60)
await_status "$first" running
tr '\0' '\n' < "$FAKE_ENGINE/args" > "$d/args"
grep -qx -- '--device=nvidia.com/gpu=0' "$d/args"
grep -qx -- '--shm-size=8g' "$d/args"
second=$(submit -gpu all -- sh -c 'echo trained')
sleep 0.5
rlock job status "$second" -json | grep -q '"blocked_reason":"needs 1 GPU(s), 0 free' || fail "no reason for waiting"
rlock gpu status -pc -json | grep -q "\"job_id\":\"$first\"" || fail "gpu status does not name the job"
rlock job cancel "$first" -json | grep -q '"status":"cancelled"' || fail "not cancelled"
await_status "$second" succeeded
rlock job logs "$second" -stream stdout -json | grep -q trained
gone

echo "--- the timeout stops the container"
slow=$(submit -gpu 1 -timeout 1s -- sleep 60)
await_status "$slow" timed_out
gone

echo "--- a card that is busy outside rlock holds the job back"
card 9000
blocked=$(submit -gpu 1 -- true)
sleep 1
rlock job status "$blocked" -json | grep -q 'outside rlock' || fail "started on a busy card"
card 100
await_status "$blocked" succeeded

echo "--- running out of memory is reported"
touch "$FAKE_ENGINE/oom"
big=$(submit -- true)
await_status "$big" failed
rlock job status "$big" -json | grep -q '"oom_killed":true' || fail "no oom_killed"
rm "$FAKE_ENGINE/oom"
gone

echo "--- images and the MCP server"
rlock images -pc -json | grep -q '"alias":"ml"'
{
    echo '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"smoke","version":"1"}}}'
    echo '{"jsonrpc":"2.0","method":"notifications/initialized"}'
    echo '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"submit_job","arguments":{"image":"ml","command":["true"],"gpu_count":1,"project":"'"$d/src"'"}}}'
    sleep 5
} | rlock mcp > "$d/mcp"
fromMCP=$(sed -nE 's/.*job_id[\\": ]+([a-f0-9]{32}).*/\1/p' "$d/mcp" | head -n 1)
[[ -n $fromMCP ]] || { cat "$d/mcp" >&2; fail "MCP returned no job"; }
await_status "$fromMCP" succeeded
gone
echo 'container job smoke passed'
