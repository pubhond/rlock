set -euo pipefail
bin=$(cd "$(dirname "$0")" && pwd)
temp=$(mktemp -d)
trap 'rm -rf "$temp"' EXIT
ssh-keygen -q -t ed25519 -N '' -f "$temp/key"
port=$(python3 -c 'import socket; s = socket.create_server(("127.0.0.1", 0)); print(s.getsockname()[1])')
cat > "$temp/config" <<CONFIG
Port $port
ListenAddress 127.0.0.1
HostKey $temp/key
PidFile none
UsePAM no
PasswordAuthentication no
KbdInteractiveAuthentication no
MaxStartups 2:100:100
CONFIG
options=$(sed -n 's|^exec /usr/sbin/sshd ||p' "$bin/start.sh" | sed "s|/var/log|$temp|")
test -n "$options"
python3 - "$port" "$temp/config" $options <<'PY'
import fcntl, os, pty, socket, subprocess, sys, time, tty
port, config, options = int(sys.argv[1]), sys.argv[2], sys.argv[3:]


def connect():
    s = socket.create_connection(("127.0.0.1", port), 3)
    s.settimeout(2)
    try:
        return s, s.recv(64)
    except OSError:
        return s, b""


window, screen = pty.openpty()
tty.setraw(screen)
flags = fcntl.fcntl(screen, fcntl.F_GETFL)
fcntl.fcntl(screen, fcntl.F_SETFL, flags | os.O_NONBLOCK)
try:
    while True:
        os.write(screen, b"x")
except BlockingIOError:
    pass
fcntl.fcntl(screen, fcntl.F_SETFL, flags)
server = subprocess.Popen(["/usr/sbin/sshd", *options, "-f", config], stdin=subprocess.DEVNULL, stdout=screen, stderr=screen)
try:
    for _ in range(50):
        try:
            socket.create_connection(("127.0.0.1", port), 1).close()
            break
        except ConnectionRefusedError:
            time.sleep(0.1)
    time.sleep(0.5)
    for s, _ in [connect() for _ in range(4)]:
        s.close()
    time.sleep(1)
    s, greeting = connect()
    s.close()
finally:
    server.kill()
if not greeting.startswith(b"SSH-2.0"):
    sys.exit("the SSH server stopped accepting connections while its window was paused")
PY
grep -q "Server listening" "$temp/rlock-ssh.log"
echo "SSH log checks passed"
