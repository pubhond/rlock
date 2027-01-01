# Run from repo root with bash. Downloads from a local server, here and on the stand-in PC.
set -euo pipefail
. "$(dirname "$0")/fixture.sh"
here=$OLDPWD/remote/testdata
mkdir -p "$d/web" "$d/pc/caches/data"
dd if=/dev/urandom of="$d/web/big.bin" bs=1000000 count=8 2>/dev/null
dd if=/dev/urandom of="$d/web/small.bin" bs=1000 count=30 2>/dev/null
go build -o "$d/bin/webserver" "$here/webserver/main.go"
"$d/bin/webserver" "$d/web" "$d/address" 2> "$d/requests" &
server=$!
trap 'kill $server; rm -rf "$d"' EXIT
until test -s "$d/address"; do sleep 0.1; done
at=$(cat "$d/address")
sum() { sha256sum "$1" | cut -d' ' -f1; }

printf '%s\n' "$at/big.bin sets/big.bin sha256=$(sum "$d/web/big.bin")" "$at/small.bin" "$at/none.bin" > "$d/list"
if rlock download -to "$d/here" -list "$d/list" 2> "$d/out"; then echo "a missing file must fail"; exit 1; fi
cmp "$d/web/big.bin" "$d/here/sets/big.bin"
cmp "$d/web/small.bin" "$d/here/small.bin"
grep -q 'FAILED none.bin: the server answered 404' "$d/out"
grep -q '2 of 3 files complete' "$d/out"

echo '{"host":"fixture","projects":{}}' > "$d/remote.json"
echo '{"*":{"RLOCK_CACHE_uv":"~/caches/uv"},"src":{"RLOCK_CACHE_data":"~/caches/data"}}' > "$d/pc/.config/rlock/worker.json"
mv "$d/bin/ssh" "$d/bin/ssh-real"
cat > "$d/bin/ssh" <<'SH'
#!/bin/bash
# The first download loses its connection after two seconds.
if [[ "$*" == *"download -serve" && ! -e "$FIXTURE/dropped" ]]; then
    touch "$FIXTURE/dropped"
    timeout 2 "$FIXTURE/bin/ssh-real" "$@"
    exit 255
fi
exec "$FIXTURE/bin/ssh-real" "$@"
SH
chmod +x "$d/bin/ssh"
: > "$d/requests"
rlock download -pc -to 'data/my set' -sha256 "$(sum "$d/web/big.bin")" "$at/big.bin" 2> "$d/out" || { cat "$d/out"; exit 1; }
cmp "$d/web/big.bin" "$d/pc/caches/data/my set/big.bin"
grep -q 'lost the connection to fixture' "$d/out"
grep -q '/big.bin bytes=[1-9]' "$d/requests"

for bad in ../x data/../../x /etc secret/x; do
    if rlock download -pc -to "$bad" "$at/small.bin" 2> "$d/out"; then echo "accepted $bad"; exit 1; fi
done
if rlock download -pc -to 'data/$(touch '"$d"'/injected)' "$at/small.bin" 2> "$d/out"; then :; fi
test ! -e "$d/injected"

# The dataset library.
if rlock download -dataset big-set "$at/small.bin" 2> "$d/out"; then echo "no library, so this must fail"; exit 1; fi
grep -q 'this machine has no dataset library' "$d/out"
mkdir "$d/pc/library"
echo '{"*":{"RLOCK_DATASETS":"~/library"},"src":{"RLOCK_CACHE_data":"~/caches/data"}}' > "$d/pc/.config/rlock/worker.json"
rlock datasets | grep -q 'library is empty'
if rlock download -dataset big-set "$at/small.bin" 2> "$d/out"; then echo "a new dataset needs a description"; exit 1; fi
grep -q 'big-set is new, so say what it is' "$d/out"
if rlock download -dataset ../x -about a -licence b "$at/small.bin" 2>/dev/null; then echo "accepted a bad name"; exit 1; fi
if rlock download -dataset big-set -about 'Random "bytes" $(id)' -licence 'CC0' "$at/small.bin" "$at/none.bin" 2> "$d/out"; then exit 1; fi
rlock datasets | grep -Eq '^big-set +incomplete +30 KB +1 +CC0 +Random "bytes" \$\(id\)$'
rlock download -dataset big-set "$at/small.bin" 2> "$d/out"
rlock datasets | grep -Eq '^big-set +ready '
rlock datasets big-set | grep -q '/datasets/big-set/small.bin  30 KB'
rlock datasets big-set | grep -q 'by src'
rlock download -dataset other -about x -licence y "$at/small.bin" 2> "$d/out"
grep -q 'not downloaded again: small.bin is in the library as /datasets/big-set/small.bin' "$d/out"
test ! -e "$d/pc/library/other"
rlock download -pc -to data/mine "$at/small.bin" 2> "$d/out"
grep -q 'also in the dataset library' "$d/out"
mkdir "$d/pc/library/by-hand"; cp "$d/web/big.bin" "$d/pc/library/by-hand/"; : > "$d/requests"
rlock datasets | grep -Eq '^by-hand +not described '
rlock download -dataset by-hand -about x -licence y -sha256 "$(sum "$d/web/big.bin")" "$at/big.bin" 2> "$d/out"
test ! -s "$d/requests"
rlock datasets by-hand -json | grep -q '"state":"ready"'

rlock download -rate 1m -to "$d/slow" "$at/big.bin" 2> "$d/first" &
until rlock status | grep -q 'downloads: HELD'; do sleep 0.1; done
rlock download -to "$d/second" "$at/small.bin" 2> "$d/out"
grep -q 'waiting for the internet line, #1 in the queue' "$d/out"
grep -q '1 of 1 files complete' "$d/first"
wait $!

# The PC stays away while another download waits, so that one goes first.
cat > "$d/bin/ssh" <<'SH'
#!/bin/bash
if [[ -e "$FIXTURE/away" ]]; then exit 255; fi
if [[ "$*" == *"download -serve" && ! -e "$FIXTURE/went" ]]; then
    touch "$FIXTURE/went"
    timeout 2 "$FIXTURE/bin/ssh-real" "$@"
    touch "$FIXTURE/away"
    exit 255
fi
exec "$FIXTURE/bin/ssh-real" "$@"
SH
rlock download -pc -rate 1m -to data/away "$at/big.bin" 2> "$d/first" &
until rlock status | grep -q 'downloads: HELD'; do sleep 0.1; done
timeout 30 rlock download -to "$d/third" "$at/small.bin" 2> "$d/out" || { cat "$d/first" "$d/out"; exit 1; }
test -e "$d/away"
grep -q 'letting another download go first' "$d/first"
rm "$d/away"
wait $! || { cat "$d/first"; exit 1; }
cmp "$d/web/big.bin" "$d/pc/caches/data/away/big.bin"
echo ok
