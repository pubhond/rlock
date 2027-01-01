set -euo pipefail
install -d -m 755 /run/sshd
/usr/sbin/sshd -t
if ! pgrep -x dockerd >/dev/null; then
  setsid /usr/bin/dockerd </dev/null >>/var/log/rlock-docker.log 2>&1 &
fi
runuser -u rlock -- python3 -I /usr/local/sbin/rlock-console.py "$$" </dev/null &
cat > /run/rlock-logs.conf <<'CONF'
su root root
compress
copytruncate
missingok
notifempty
/var/log/rlock-docker.log /var/log/rlock-ssh.log {
  daily
  maxsize 20M
  rotate 7
}
/var/lib/docker/containers/*/*-json.log {
  size 50M
  rotate 2
}
CONF
while kill -0 "$$" 2>/dev/null; do
  /usr/sbin/logrotate -s /var/lib/logrotate/rlock.status /run/rlock-logs.conf || true
  sleep 3600
done </dev/null &
exec /usr/sbin/sshd -D -E /var/log/rlock-ssh.log
