engine="$(cd "$(dirname "$0")" && pwd)/fake-engine"
. "$(dirname "$0")/fixture.sh"
ln -s "$engine" "$d/bin/podman"
ln -s "$engine" "$d/bin/docker"
settings="$d/pc/.config/rlock/worker.json"
log="$d/pc/state/cleanup.log"
uv="$d/pc/caches/uv"
settle() {
    for _ in $(seq 50); do
        "$@" && return 0
        sleep 0.1
    done
    return 1
}
end_job() {
    rm -f "$d/bin/calls" "$log" "$d"/pc/.cache/rlock/{cleanup,docker,trimmed}
    HOME="$d/pc" RLOCK_DIR="$d/pc/state" "$@" rlock worker clean 0123456789abcdef0123456789abcdef
    settle grep -qs 'cleanup done' "$log"
}
mkdir -p "$d/pc/.cache/rlock" "$d/pc/state" "$uv/archive-v0"
touch "$uv/CACHEDIR.TAG"
head -c 2000000 /dev/zero > "$uv/archive-v0/wheel"
echo '[{"Id":"base","Created":"2020-01-01T00:00:00Z","Config":{"Labels":{"team.keep":"true"}}},{"Id":"layer","Created":"2020-01-01T00:00:00Z"}]' > "$d/bin/image.json"

echo '{"*":{"RLOCK_CLEANUP":"daily","RLOCK_CLEANUP_KEEP_LABELS":"team.keep"},"src":{"RLOCK_CONTAINER_ENGINE":"podman"}}' > "$settings"
end_job env RLOCK_CONTAINER_ENGINE=podman
grep -qx 'docker rmi base' "$d/bin/calls"
never grep -q '^podman' "$d/bin/calls"
test -e "$uv/archive-v0/wheel"

echo "{\"*\":{\"RLOCK_CLEANUP\":\"daily\",\"RLOCK_CLEANUP_KEEP_LABELS\":\"team.keep\",\"RLOCK_CONTAINER_ENGINE\":\"podman\",\"RLOCK_CLEANUP_UV_GB\":\"0.001\",\"RLOCK_CLEANUP_UV_DIR\":\"$uv\"}}" > "$settings"
end_job env
grep -qx 'podman rmi layer' "$d/bin/calls"
never grep -q 'rmi base' "$d/bin/calls"
never grep -q '^docker' "$d/bin/calls"
grep -q 'removed uv downloads' "$log"
test ! -e "$uv/archive-v0"
test -e "$uv/CACHEDIR.TAG"

echo '{"*":{}}' > "$settings"
rm "$d/bin/calls"
HOME="$d/pc" RLOCK_CONTAINER_ENGINE=podman rlock cleanup | grep -q 'would remove image layer'
never grep -qE '^docker| rmi? ' "$d/bin/calls"
never env HOME="$d/pc" RLOCK_CONTAINER_ENGINE=lxc rlock cleanup 2> "$d/err"
grep -q 'must be podman or docker' "$d/err"
echo "Cleanup with a chosen container engine passed"
