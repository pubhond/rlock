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
go=1.27.5 gosum=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
node=26.15.1 nodesum=382e7f8a496c242fcfa2063d23d7904cb5b0629a6cb059e26548f047511e41ae
work=$(mktemp -d)
fetch() {
  curl -fsSL --retry 3 "$1" -o "$2"
  echo "$3  $2" | sha256sum -c -
}
if [[ $(head -n1 /opt/go/VERSION 2>/dev/null || true) != "go$go" ]]; then
  fetch "https://go.dev/dl/go$go.linux-amd64.tar.gz" "$work/go.tar.gz" "$gosum"
  rm -rf /opt/go
  tar -xozf "$work/go.tar.gz" -C /opt
  ln -sf /opt/go/bin/go /usr/local/bin/go
  ln -sf /opt/go/bin/gofmt /usr/local/bin/gofmt
fi
if [[ $(node --version 2>/dev/null || true) != "v$node" ]]; then
  fetch "https://nodejs.org/dist/v$node/node-v$node-linux-x64.tar.xz" "$work/node.tar.xz" "$nodesum"
  tar -xoJf "$work/node.tar.xz" --strip-components=1 -C /usr/local
fi
rm -rf "$work"
go version
node --version
docker compose version
ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub
