#!/bin/bash
set -euo pipefail
tools=$HOME/.rlock-tools
bin=$tools/bin
machine=$(uname -m)
want="$machine $(sha256sum <"$0")"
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
case $machine in
  x86_64)
    arch=amd64 chrome=chrome-linux64
    buf=a5207dc47826c273d84ce310b803e802c44d5de7d00e999ab3f240905696a0b8
    terraform=c020da3e2b9e6ab1484119034bfe4233aa2b1669fc10e2455edded020ccd0510
    uv=5ef099434875a9c9178db4c6d058b829f9b0619aaf9258ee38dec848acc216b9
    shellcheck=11b3672390576d2dc9d7172d52d51a90f917100b07e0f840a1a96bcc6bc9294e
    actionlint=8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8
    ;;
  aarch64)
    arch=arm64 chrome=chrome-linux-arm64
    buf=fdb1d5ab6aedbc5b87974e6266ac45c34335fc68675682809871185d0df8ed49
    terraform=f776c79bfd8ab9c2ddef36a2a2c27b8b44f9cd0ab56f7e6ce1e39e5884a985db
    uv=8c02faed8eca1fba99194a9ee56c4795ff78d894bb28559cc2898257d7a88fef
    shellcheck=67c620344c90f87fe229844d537bc45499c9e6bb93efeb136d0ccf05b6f51aed
    actionlint=325e971b6ba9bfa504672e29be93c24981eeb1c07576d730e9f7c8805afff0c6
    ;;
esac
fetch https://releases.hashicorp.com/terraform/1.17.3/terraform_1.17.3_linux_$arch.zip terraform.zip $terraform &
fetch $github/astral-sh/uv/releases/download/0.14.0/uv-$machine-unknown-linux-gnu.tar.gz uv.tar.gz $uv &
fetch $github/koalaman/shellcheck/releases/download/v0.12.0/shellcheck-v0.12.0.linux.$machine.tar.gz shellcheck.tar.gz $shellcheck &
fetch $github/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_linux_$arch.tar.gz actionlint.tar.gz $actionlint &
fetch $github/bufbuild/buf/releases/download/v1.76.0/buf-Linux-$machine buf $buf &
npm install --global --prefix "$tools" --no-fund --no-audit --loglevel error agent-browser@0.36.0 pnpm@10.33.0 &
for job in $(jobs -p); do wait "$job"; done
python3 -m zipfile -e terraform.zip terraform
tar -xzf uv.tar.gz --strip-components=1
tar -xzf shellcheck.tar.gz --strip-components=1
tar -xzf actionlint.tar.gz actionlint
install -m 755 terraform/terraform uv uvx shellcheck actionlint buf "$bin"
UV_TOOL_DIR=$tools/uv UV_TOOL_BIN_DIR=$bin UV_PYTHON_PREFERENCE=only-system "$bin/uv" tool install --quiet copier==9.19.3
rm "$bin/agent-browser"
cat >"$bin/agent-browser" <<END
#!/bin/bash
browsers=("\$HOME"/.cache/ms-playwright/chromium-*/$chrome/chrome)
export AGENT_BROWSER_EXECUTABLE_PATH=\${AGENT_BROWSER_EXECUTABLE_PATH:-\${browsers[-1]}}
export AGENT_BROWSER_ARGS=\${AGENT_BROWSER_ARGS:---no-sandbox}
exec node "$tools/lib/node_modules/agent-browser/bin/agent-browser.js" "\$@"
END
chmod 755 "$bin/agent-browser"
echo "$want" >"$tools/installed"
