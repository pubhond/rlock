set -euo pipefail
bin=$(cd "$(dirname "$0")" && pwd)
temp=$(mktemp -d)
trap 'pkill -f "$temp/" || true; rm -rf "$temp"' EXIT
cat > "$temp/proxy" <<'PROXY'
#!/bin/bash
echo $$ > "$(dirname "$0")/proxy.pid"
while :; do sleep 0.2; done
PROXY
cat > "$temp/dockerd" <<'DOCKERD'
#!/bin/bash
trap : HUP
"$(dirname "$0")/proxy" &
while :; do sleep 0.2; done
DOCKERD
chmod +x "$temp/proxy" "$temp/dockerd"
{
    grep '/usr/bin/dockerd' "$bin/start.sh" | sed "s|/usr/bin/dockerd|$temp/dockerd|; s|/var/log|$temp|"
    echo "while [ ! -s '$temp/proxy.pid' ]; do sleep 0.1; done"
} > "$temp/start"
python3 - "$temp/start" <<'PY'
import os, pty, sys
pid, window = pty.fork()
if pid == 0:
    os.execvp("bash", ["bash", sys.argv[1]])
os.waitpid(pid, 0)
os.close(window)
PY
sleep 1
if ! kill -0 "$(cat "$temp/proxy.pid")" 2>/dev/null; then
    echo "closing the window stopped Docker's port forwarding"
    exit 1
fi
echo "Docker window checks passed"
