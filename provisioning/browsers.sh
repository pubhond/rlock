set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
export PATH="/usr/local/bin:$PATH"
version=1.66.1
npx --yes "playwright@$version" install-deps chromium firefox webkit
npx --yes "playwright@$version" install chrome msedge
runuser -u rlock -- env HOME=/home/rlock npx --yes "playwright@$version" install chromium firefox webkit
