set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq openssh-server rsync curl ca-certificates make gcc git jq docker.io docker-compose-v2 postgresql-client procps xz-utils "$@"
if [[ $(uname -r) == 4.19.*-microsoft* ]]; then
  update-alternatives --set iptables /usr/sbin/iptables-legacy
  update-alternatives --set ip6tables /usr/sbin/ip6tables-legacy
fi
id rlock >/dev/null 2>&1 || useradd -m -s /bin/bash rlock
usermod -aG docker rlock
install -d -o rlock -g rlock -m 700 /home/rlock/.ssh
install -m 600 -o rlock -g rlock /root/runner.pub /home/rlock/.ssh/authorized_keys
ssh-keygen -A
install -d -m 755 /run/sshd
cat > /etc/ssh/sshd_config.d/00-rlock.conf <<'CONFIG'
Port 2222
AllowUsers rlock
PermitRootLogin no
PasswordAuthentication no
AuthenticationMethods publickey
DisableForwarding yes
CONFIG
/usr/sbin/sshd -t
cat > /etc/wsl.conf <<'CONFIG'
[automount]
enabled=false
mountFsTab=false
[interop]
enabled=false
appendWindowsPath=false
CONFIG
if [ ! -x /opt/go/bin/go ]; then
  archive=go1.27.5.linux-amd64.tar.gz
  expected=$(curl -fsSL 'https://go.dev/dl/?mode=json&include=all' | jq -er --arg file "$archive" '.[] | .files[] | select(.filename==$file) | .sha256')
  curl -fsSL --retry 3 "https://go.dev/dl/$archive" -o "/tmp/$archive"
  echo "$expected  /tmp/$archive" | sha256sum -c -
  tar -xzf "/tmp/$archive" -C /opt
  ln -sf /opt/go/bin/go /usr/local/bin/go
  ln -sf /opt/go/bin/gofmt /usr/local/bin/gofmt
fi
if [[ $(node --version 2>/dev/null || true) != v26.* ]]; then
  url=https://nodejs.org/dist/latest-v26.x
  curl -fsSL "$url/SHASUMS256.txt" | grep ' linux-x64.tar.xz$\|-linux-x64.tar.xz$' > /tmp/node-checksum
  read -r _ archive < /tmp/node-checksum
  cd /tmp
  curl -fsSL --retry 3 "$url/$archive" -o "$archive"
  sha256sum -c /tmp/node-checksum
  tar -xJf "$archive" --strip-components=1 -C /usr/local
fi
go version
node --version
docker compose version
ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub
