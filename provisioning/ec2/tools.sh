#!/bin/bash
set -euo pipefail
tools=$HOME/.rlock-tools
bin=$tools/bin
want=$(sha256sum <"$0")
if [[ -f $tools/installed && $(<"$tools/installed") == "$want" ]]; then exit 0; fi
rm -rf "$tools"
mkdir -p "$bin"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
fetch() {
  curl -fsSL --retry 3 --max-time 120 "$1" -o "$2"
  echo "$3  $2" | sha256sum -c --quiet -
}
github=https://github.com
fetch https://releases.hashicorp.com/terraform/1.17.3/terraform_1.17.3_linux_amd64.zip terraform.zip c020da3e2b9e6ab1484119034bfe4233aa2b1669fc10e2455edded020ccd0510 &
fetch $github/astral-sh/uv/releases/download/0.14.0/uv-x86_64-unknown-linux-gnu.tar.gz uv.tar.gz 5ef099434875a9c9178db4c6d058b829f9b0619aaf9258ee38dec848acc216b9 &
fetch $github/koalaman/shellcheck/releases/download/v0.12.0/shellcheck-v0.12.0.linux.x86_64.tar.gz shellcheck.tar.gz 11b3672390576d2dc9d7172d52d51a90f917100b07e0f840a1a96bcc6bc9294e &
fetch $github/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_linux_amd64.tar.gz actionlint.tar.gz 8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8 &
npm install --global --prefix "$tools" --no-fund --no-audit --loglevel error agent-browser@0.36.0 &
for job in $(jobs -p); do wait "$job"; done
python3 -m zipfile -e terraform.zip terraform
tar -xzf uv.tar.gz --strip-components=1
tar -xzf shellcheck.tar.gz --strip-components=1
tar -xzf actionlint.tar.gz actionlint
install -m 755 terraform/terraform uv uvx shellcheck actionlint "$bin"
UV_TOOL_DIR=$tools/uv UV_TOOL_BIN_DIR=$bin UV_PYTHON_PREFERENCE=only-system "$bin/uv" tool install --quiet copier==9.19.3
rm "$bin/agent-browser"
cat >"$bin/agent-browser" <<END
#!/bin/bash
browsers=("\$HOME"/.cache/ms-playwright/chromium-*/chrome-linux64/chrome)
export AGENT_BROWSER_EXECUTABLE_PATH=\${AGENT_BROWSER_EXECUTABLE_PATH:-\${browsers[-1]}}
export AGENT_BROWSER_ARGS=\${AGENT_BROWSER_ARGS:---no-sandbox}
exec node "$tools/lib/node_modules/agent-browser/bin/agent-browser.js" "\$@"
END
chmod 755 "$bin/agent-browser"
echo "$want" >"$tools/installed"
