#!/bin/bash
set -euo pipefail
shutdown -h +20
trap 'echo "RLOCK_FAILED line $LINENO" >/dev/console; shutdown -h +5' ERR
echo "RLOCK_HOST $(cut -d' ' -f1,2 /etc/ssh/ssh_host_ed25519_key.pub)" >/dev/console
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq locales rsync gawk curl ca-certificates jq make gcc git zip postgresql postgresql-contrib
locale-gen en_US.UTF-8
systemctl disable --now postgresql
export PATH=/usr/local/bin:$PATH
useradd -m -s /bin/bash rlock
echo RLOCK_ATTACH >/dev/console
for i in {1..300}; do
  device=$(lsblk -dnbo NAME,SIZE,TYPE | gawk '$2==88*1024*1024*1024 && $3=="disk" {print "/dev/"$1}')
  if [[ -b $device ]]; then break; fi
  sleep 2
done
test -b "$device"
if [[ @FRESH@ == yes ]]; then
  if blkid "$device"; then exit 1; fi
  mkfs.ext4 -m 1 "$device"
fi
uuid=$(blkid -s UUID -o value "$device")
test -n "$uuid"
echo "UUID=$uuid /home/rlock ext4 defaults 0 2" >> /etc/fstab
mount /home/rlock
chown rlock:rlock /home/rlock
echo 'restrict @KEY@' >/etc/ssh/rlock.pub
chmod 644 /etc/ssh/rlock.pub
echo 'AuthorizedKeysFile /etc/ssh/rlock.pub
AllowUsers rlock
PasswordAuthentication no
DisableForwarding yes' >/etc/ssh/sshd_config.d/00-rlock.conf
install -d -m 755 /run/sshd
/usr/sbin/sshd -t
systemctl enable --now ssh.service
systemctl reload ssh.service
cat >/usr/local/sbin/rlock-seal <<'EOF'
#!/bin/bash
set -euo pipefail
[[ $1 =~ ^([1-9]|[12][0-9]|30)$ && $2 =~ ^vol-[0-9a-f]+$ ]] || exit 2
device=$(lsblk -dno NAME,SERIAL | gawk -v serial="${2/-/}" '$2==serial {print "/dev/"$1}')
test -n "$device"
shutdown -h "+$1"
systemctl stop rlock docker.socket docker
mkfs.ext4 -q -F -m 1 "$device"
mount "$device" /mnt
cd /home/rlock
for name in .npm/_cacache .cache/ms-playwright go/pkg/mod .docker-data .rlock-tools; do
  if [[ -e $name ]]; then cp -a --parents "$name" /mnt; fi
done
chown rlock:rlock /mnt
umount /mnt
EOF
chmod 755 /usr/local/sbin/rlock-seal
echo 'rlock ALL=(root) NOPASSWD: /usr/bin/systemctl poweroff, /usr/local/sbin/rlock-seal' >/etc/sudoers.d/rlock
chmod 440 /etc/sudoers.d/rlock
arch=amd64 node=x64 lintsum=9bb2f6f4a1d527a30f4dbf185efcb6435e86578f3bef62eb0a476467ca15e758
if [[ $(uname -m) == aarch64 ]]; then
  arch=arm64 node=arm64 lintsum=528fd13315d32c624407cbd1f8e0193cbb469c3911ff5c998fbc5a40091e1066
fi
archive=go1.27.5.linux-$arch.tar.gz
expected=$(curl -fsSL 'https://go.dev/dl/?mode=json&include=all' | jq -er --arg file "$archive" '.[] | .files[] | select(.filename==$file) | .sha256')
curl -fsSL --retry 3 "https://go.dev/dl/$archive" -o "/tmp/$archive"
echo "$expected  /tmp/$archive" | sha256sum -c -
tar -xzf "/tmp/$archive" -C /opt
ln -s /opt/go/bin/go /usr/local/bin/go
ln -s /opt/go/bin/gofmt /usr/local/bin/gofmt
lint=golangci-lint-2.16.0-linux-$arch
curl -fsSL --retry 3 "https://github.com/golangci/golangci-lint/releases/download/v2.16.0/$lint.tar.gz" -o /tmp/lint.tar.gz
echo "$lintsum  /tmp/lint.tar.gz" | sha256sum -c -
tar -xzf /tmp/lint.tar.gz --strip-components=1 -C /usr/local/bin "$lint/golangci-lint"
runuser -u rlock -- env GOMAXPROCS=8 /usr/local/bin/go install github.com/go-gremlins/gremlins/cmd/gremlins@v0.10.2
install -d -m 1777 /run/rlock-work
echo 'tmpfs /run/rlock-work tmpfs rw,nosuid,nodev,mode=1777,size=38% 0 0' >>/etc/fstab
mount /run/rlock-work
install -d /etc/docker
echo '{"data-root":"/home/rlock/.docker-data","log-driver":"local","features":{"containerd-snapshotter":false}}' >/etc/docker/daemon.json
apt-get install -y -qq docker.io docker-compose-v2 docker-buildx xvfb xz-utils python3-openpyxl
usermod -aG docker rlock
install -d /etc/systemd/system/docker.service.d
printf '[Unit]\nRequiresMountsFor=/home/rlock\n' >/etc/systemd/system/docker.service.d/rlock.conf
systemctl daemon-reload
systemctl enable --now docker
docker info >/dev/null
docker compose version
docker buildx version
nodeurl=https://nodejs.org/dist/latest-v26.x
curl -fsSL --retry 3 "$nodeurl/SHASUMS256.txt" | grep " node-v26\..*-linux-$node\.tar\.xz$" > /tmp/node-checksum
read -r _ nodearchive < /tmp/node-checksum
curl -fsSL --retry 3 "$nodeurl/$nodearchive" -o "/tmp/$nodearchive"
(cd /tmp && sha256sum -c node-checksum)
tar -xJf "/tmp/$nodearchive" --strip-components=1 -C /usr/local
node --version
npm --version
cat >/usr/local/lib/rlock-tools.sh <<'EOF'
@TOOLS@
EOF
runuser -u rlock -- env HOME=/home/rlock bash /usr/local/lib/rlock-tools.sh || echo "RLOCK_NOTE tools are missing" >/dev/console
@BROWSERS@
apt-get clean
runuser -u rlock -- env HOME=/home/rlock docker info >/dev/null
cat >/usr/local/bin/local-services <<'EOF'
#!/bin/sh
test "$1" = postgres && echo "$DATABASE_URL"
EOF
chmod 755 /usr/local/bin/local-services
cat >/usr/local/bin/rlock-watch <<'EOF'
@WATCH@
EOF
cat >/usr/local/bin/rlock-worker <<'EOF'
#!/usr/bin/python3
@WORKER@
EOF
chmod 755 /usr/local/bin/rlock-worker
cat >/etc/systemd/system/rlock.service <<EOF
[Unit]
After=network.target docker.service
RequiresMountsFor=/home/rlock /run/rlock-work
StartLimitAction=poweroff
[Service]
User=rlock
WorkingDirectory=/home/rlock
Environment=PATH=/home/rlock/.rlock-tools/bin:/home/rlock/go/bin:/usr/local/bin:/usr/bin:/bin:$(pg_config --bindir)
ExecStart=/usr/local/bin/rlock-worker serve @SLOTS@ @IDLE@
Restart=on-failure
RestartSec=2
TimeoutStopSec=15
[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable --now rlock
sleep 3
systemctl is-active rlock
shutdown -c
@LIMIT@
echo "RLOCK_HOST $(cut -d' ' -f1,2 /etc/ssh/ssh_host_ed25519_key.pub)" >/dev/console
echo RLOCK_READY >/dev/console
