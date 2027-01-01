set -euo pipefail
bin=$(cd "$(dirname "$0")" && pwd)
export PATH="$bin:$PATH"
temp=$(mktemp -d)
trap 'rm -rf "$temp"' EXIT
cd "$temp"
export HOME="$temp" RLOCK_NPM_PROJECT=example-app npm_config_offline=true
cache="$HOME/.cache/rlock/npm-v1/$RLOCK_NPM_PROJECT"
mkdir -p source/apps/sample
echo '{"name":"root","private":true,"workspaces":["apps/*"]}' >source/package.json
echo '{"name":"sample","version":"1.0.0"}' >source/apps/sample/package.json
(cd source && npm install --package-lock-only --no-audit --no-fund)

job() {
    cp -R source "$1"
    (cd "$1" && npm ci --no-audit --no-fund "${@:2}") >"$1.log" 2>&1
}

job first &
first=$!
job second --prefer-offline &
second=$!
wait "$first"
wait "$second"
test "$(grep -l 'cache miss' first.log second.log | wc -l)" -eq 1
test "$(grep -l 'cache hit' first.log second.log | wc -l)" -eq 1
test "$(realpath second/node_modules/sample)" = "$temp/second/apps/sample"
echo dirty >first/node_modules/.package-lock.json
test "$(cat second/node_modules/.package-lock.json)" != dirty
job dry --dry-run
test ! -e dry/node_modules
if grep -q 'rlock:' dry.log; then exit 1; fi

printf broken >"$cache"/*.tar.gz
job recovered
grep -q 'restore failed' recovered.log
job restored
grep -q 'cache hit' restored.log
echo >>source/package-lock.json
job lock
grep -q 'cache miss' lock.log
echo >>source/apps/sample/package.json
job workspace
grep -q 'cache miss' workspace.log
echo >>source/package.json
job manifest
grep -q 'cache miss' manifest.log
NODE_ENV=production job production
grep -q 'cache miss' production.log
test "$(find "$cache" -name '*.tar.gz' | wc -l)" -eq 4

echo '{"name":"root","private":true,"workspaces":["apps/*"],"scripts":{"postinstall":"touch ran"}}' >source/package.json
job hook
test -f hook/ran
if grep -q 'rlock:' hook.log; then exit 1; fi
echo '{"name":"root","workspaces":["apps/*"],"dependencies":{"missing":"1.0.0"}}' >source/package.json
if job failed; then exit 1; fi
if job retry; then exit 1; fi
grep -q 'cache miss' failed.log
grep -q 'cache miss' retry.log
echo 'npm cache checks passed'
