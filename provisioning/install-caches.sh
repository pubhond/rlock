set -euo pipefail
cd "$(dirname "$0")"
test "$HOME" = /home/rlock
test -x /usr/local/bin/npm
test -x /usr/local/bin/npx
test -x /usr/bin/git
config="$HOME/.config/rlock"
bin="$HOME/.local/share/rlock/bin"
install -d -m 700 "$config" "$bin"
stage=$(mktemp -d "$config/.install.XXXXXXXX")
trap 'rm -rf "$stage"' EXIT

# local/ holds what belongs to your own projects and is not part of rlock. All of it is optional:
# worker.json (merged into the worker's), *.compose.yaml, and volumes (one Docker volume name per line).
if [ -f local/worker.json ]; then
    python3 - "$config/worker.json" "$stage/worker.json" <<'PY'
import json
import sys
from pathlib import Path

existing, target = map(Path, sys.argv[1:])
config = json.loads(existing.read_bytes()) if existing.exists() else {}
for project, env in json.loads(Path("local/worker.json").read_bytes()).items():
    config.setdefault(project, {}).update(env)
target.write_text(json.dumps(config, indent=2) + "\n")
PY
fi

if [ -f local/volumes ]; then
    while read -r volume; do
        if [ -n "$volume" ]; then docker volume create "$volume" </dev/null; fi
    done <local/volumes
fi
for command in npm npx git; do
    install -m 755 "$command" "$stage/$command"
    mv "$stage/$command" "$bin/$command"
done
for file in local/*.compose.yaml; do
    [ -f "$file" ] || continue
    install -m 600 "$file" "$stage/${file#local/}"
    mv "$stage/${file#local/}" "$config/${file#local/}"
done
if [ -f "$stage/worker.json" ]; then
    chmod 600 "$stage/worker.json"
    mv "$stage/worker.json" "$config/worker.json"
fi
