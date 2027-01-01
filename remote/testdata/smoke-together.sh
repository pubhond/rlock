# Run from repo root with bash on Linux. Several runs at once on this machine, from worktrees of one project.
set -euo pipefail
unset RLOCK_HELD RLOCK_WORKER RLOCK_JOBS
. "$(dirname "$0")/fixture.sh"
for w in one two three four; do git worktree add -q "$d/$w"; done
config() { printf '%s\n' "$1" > "$d/config.json"; }
send() { (cd "$d/$1" && exec rlock run -target local "${@:3}" -- sh -c "touch $d/$2-started; until test -e $d/$2-end; do sleep 0.1; done") > "$d/$2-out" 2>&1 & }
there() { for _ in $(seq 600); do if test -e "$d/$1-started"; then return; fi; sleep 0.1; done; echo "never started: $1"; rlock status; uptime; exit 1; }
end() { for n in "$@"; do touch "$d/$n-end"; done; }

config '{"jobs":3,"share_worktrees":["src"],"ports":["with-server"]}'
send one a; there a
send two b; there b
send two same
printf 'touch %s/server-started\n: with-server\nuntil test -e %s/server-end; do sleep 0.1; done\n' "$d" "$d" > "$d/server.sh"
sed 's/server-/other-/g' "$d/server.sh" > "$d/other.sh"
(cd "$d/three" && exec rlock run -target local -- sh "$d/server.sh") > "$d/server-out" 2>&1 &
there server
rlock status
test ! -e "$d/same-started"
(cd "$d/four" && exec rlock run -target local -- sh "$d/other.sh") > "$d/other-out" 2>&1 &
end b; there same
end a; sleep 13
test ! -e "$d/other-started"
send one timing -alone
until rlock status | grep -q timing-started; do sleep 0.1; done
end server; there other
sleep 1
test ! -e "$d/timing-started"
end same other; there timing
send four late
sleep 12
test ! -e "$d/late-started"
end timing; there late; end late
wait
if rlock run -alone -target pc -- true 2>/dev/null; then exit 1; fi

# Estimates: servers on different ports go together, and small scripts do not wait.
rm "$d"/*-started "$d"/*-end
(cd "$d/one" && exec rlock run -target local -needs cores=1,mem=200m,time=5m,ports=5020 -- sh "$d/server.sh") > "$d/server-out" 2>&1 &
there server
(cd "$d/two" && exec rlock run -target local -needs cores=1,mem=200m,time=5m,ports=5020 -- sh "$d/other.sh") > "$d/other-out" 2>&1 &
printf 'sleep 2\n' > "$d/small.sh"
(cd "$d/one" && timeout 9 rlock run -target local -needs cores=1,mem=200m,time=5s,ports=none -- sh "$d/small.sh") 2> "$d/small-out"
grep -q 'expected to be short and small' "$d/small-out"
sleep 5
test ! -e "$d/other-started"
sed 's/server-/third-/g' "$d/server.sh" > "$d/third.sh"
(cd "$d/three" && exec rlock run -target local -needs cores=1,mem=200m,time=5m,ports=5021 -- sh "$d/third.sh") > "$d/third-out" 2>&1 &
there third
test ! -e "$d/other-started"
end server; there other; end other third
wait
(cd "$d/one" && rlock run -target local -- sh "$d/small.sh") 2> "$d/small-out"
grep -q 'Estimate for the next time: -needs cores=1,mem=0.5g,time=30s' "$d/small-out"
if rlock run -needs cores=lots -- true 2>/dev/null; then exit 1; fi

config '{}'
rm "$d"/*-started "$d"/*-end
send one a; there a
send two b
sleep 13
test ! -e "$d/b-started"
end a; there b; end b
wait
echo ok
