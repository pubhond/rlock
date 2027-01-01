set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
export PATH="/usr/local/bin:$PATH"
version=1.66.1
npx --yes "playwright@$version" install-deps chromium firefox webkit
branded=(chrome)
if [[ $(uname -m) == x86_64 ]]; then branded+=(msedge); fi
npx --yes "playwright@$version" install "${branded[@]}"
runuser -u rlock -- env HOME=/home/rlock npx --yes "playwright@$version" install chromium firefox webkit
