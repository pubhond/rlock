#!/bin/bash
# Stands in for podman and docker in container_test.go. It runs the command of
# a "container" as a plain process that outlives the engine client, and keeps
# its state in $FAKE_ENGINE. Files there switch on faults.
set -u
s=$FAKE_ENGINE
echo "$*" | head -n 1 >> "$s/calls"
fail() { echo "Error: $1" >&2; exit "${2:-1}"; }

create() {
    mkdir -p "$s/c/$name"
    echo "$job" > "$s/c/$name/job"
}
supervise() {
    [ -e "$s/deaf" ] && trap '' TERM
    "$@" &
    echo $! > "$s/c/$name/pid"
    wait $!
    code=$?
    if [ -e "$s/oom" ]; then touch "$s/c/$name/oom"; code=137; fi
    [ -d "$s/c/$name" ] && echo "$code" > "$s/c/$name/exit"
}

case $1 in
run)
    printf '%s\0' "$@" > "$s/args"
    env > "$s/env"
    [ -e "$s/refuse" ] && fail "cannot find the device" 125
    shift
    while [ "${1#-}" != "$1" ]; do
        case $1 in
        --name=*) name=${1#--name=} ;;
        --label=rlock.job_id=*) job=${1##*=} ;;
        esac
        shift
    done
    shift
    set -m
    if [ -e "$s/pull" ]; then touch "$s/pulling"; exec sleep 60; fi
    if [ -e "$s/late" ]; then
        { sleep 0.4; create; supervise "$@"; } > /dev/null 2>&1 &
        touch "$s/pulling"
        exec sleep 60
    fi
    create
    if ! command -v "$1" > /dev/null; then echo "$1: not found" >&2; exit 127; fi
    supervise "$@" &
    if [ -e "$s/lost" ]; then sleep 0.3; exit 1; fi
    wait $!
    exit "$(cat "$s/c/$name/exit")"
    ;;
ps)
    [ -e "$s/down" ] && fail "cannot connect"
    want=
    for a in "$@"; do case $a in --filter=label=rlock.job_id=*) want=${a##*=} ;; esac; done
    for c in "$s"/c/*/; do
        [ -e "$c/job" ] && [ "$(cat "$c/job")" = "$want" ] && basename "$c"
    done
    exit 0
    ;;
inspect)
    [ -e "$s/blind" ] && fail "cannot inspect"
    c=$s/c/$3
    [ -d "$c" ] || fail "no such container $3"
    status=created code=0 oom=false started=0001-01-01T00:00:00Z
    if [ -e "$c/pid" ]; then status=running started=2026-01-02T03:04:05.678+02:00; fi
    if [ -e "$c/exit" ]; then status=exited code=$(cat "$c/exit"); fi
    [ -e "$c/oom" ] && oom=true
    echo "[{\"Id\":\"x\",\"State\":{\"Status\":\"$status\",\"OOMKilled\":$oom,\"ExitCode\":$code,\"StartedAt\":\"$started\"}}]"
    ;;
stop)
    [ -e "$s/unstoppable" ] && fail "cannot stop"
    c=$s/c/$4
    [ -d "$c" ] || fail "no such container $4"
    [ -e "$c/pid" ] || exit 0
    kill -TERM "$(cat "$c/pid")" 2> /dev/null
    for _ in $(seq $(($3 * 10))); do
        [ -e "$c/exit" ] && exit 0
        sleep 0.1
    done
    kill -KILL "$(cat "$c/pid")" 2> /dev/null
    for _ in 1 2 3 4 5 6 7 8 9 10; do
        [ -e "$c/exit" ] && exit 0
        sleep 0.1
    done
    ;;
rm)
    [ -e "$s/stuck" ] && fail "device or resource busy"
    c=$s/c/$4
    [ -e "$c/pid" ] && [ ! -e "$c/exit" ] && kill -KILL "$(cat "$c/pid")" 2> /dev/null
    # The process that was just killed may still write its exit code there.
    for _ in $(seq 50); do rm -rf "$c" 2> /dev/null; [ -e "$c" ] || break; sleep 0.02; done
    ;;
image)
    [ -e "$s/down" ] && fail "cannot connect"
    f=$s/images/$(echo "$3" | tr '/:' '__')
    [ -e "$f" ] || fail "$3: image not known" 125
    cat "$f"
    ;;
*) fail "unexpected call $*" ;;
esac
