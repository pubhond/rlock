set -euo pipefail
bin=$(cd "$(dirname "$0")" && pwd)
temp=$(mktemp -d)
trap 'kill "$writer" 2>/dev/null || true; rm -rf "$temp"' EXIT
mkdir -p "$temp/containers/a"
sed -n "/^cat > .*<<'CONF'/,/^CONF$/p" "$bin/start.sh" | sed "1d;\$d;/^su /d;s|/var/log|$temp|g;s|/var/lib/docker|$temp|" > "$temp/conf"
chmod 600 "$temp/conf"
test -s "$temp/conf"
rotate() { /usr/sbin/logrotate -s "$temp/status" "$temp/conf"; }
yesterday() { sed -i "s/ [0-9]*-[0-9]*-[0-9]*-.*/ $(date -d '2 days ago' +%Y-%-m-%-d)-0:0:0/" "$temp/status"; }

echo 'kept from before' > "$temp/rlock-ssh.log.1"
echo 'ssh one' > "$temp/rlock-ssh.log"
(while :; do echo 'docker line'; sleep 0.05; done) >> "$temp/rlock-docker.log" &
writer=$!
truncate -s 51M "$temp/containers/a/a-json.log"
rotate
test -s "$temp/rlock-ssh.log"
test -e "$temp/containers/a/a-json.log.1.gz"
test ! -s "$temp/containers/a/a-json.log"

for _ in $(seq 9); do
  yesterday
  sleep 0.2
  echo 'ssh next' >> "$temp/rlock-ssh.log"
  rotate
done
test "$(ls "$temp"/rlock-docker.log.*.gz | wc -l)" = 7
zcat "$temp/rlock-docker.log.1.gz" | grep -qx 'docker line'
sleep 0.2
grep -qx 'docker line' "$temp/rlock-docker.log"
truncate -s 21M "$temp/rlock-docker.log"
rotate
test "$(stat -c %s "$temp/rlock-docker.log")" -lt 1000000
echo "Log rotation checks passed"
