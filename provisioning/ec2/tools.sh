#!/bin/bash
set -euo pipefail
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
export HOME=$work
bin=/usr/local/bin
machine=$(uname -m)
fetch() {
  curl -fsSL --retry 3 --max-time 120 "$1" -o "$2"
  echo "$3  $2" | sha256sum -c --quiet -
}
github=https://github.com
copier=copier-9.19.3-py3-none-any.whl
case $machine in
  x86_64)
    arch=amd64 chrome=chrome-linux64
    buf=a5207dc47826c273d84ce310b803e802c44d5de7d00e999ab3f240905696a0b8
    terraform=c020da3e2b9e6ab1484119034bfe4233aa2b1669fc10e2455edded020ccd0510
    uv=5ef099434875a9c9178db4c6d058b829f9b0619aaf9258ee38dec848acc216b9
    shellcheck=11b3672390576d2dc9d7172d52d51a90f917100b07e0f840a1a96bcc6bc9294e
    actionlint=8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8
    tflint=cca9d13e2e1d7a2c627af60ff899a3c9b74212899416aeb96ec764d2ef954537
    trivy=c9504e6ff8184b91e8e7266c84ad8538f76347f1e5488e07cb083855883cd9a6 trivyarch=64bit
    ;;
  aarch64)
    arch=arm64 chrome=chrome-linux-arm64
    buf=fdb1d5ab6aedbc5b87974e6266ac45c34335fc68675682809871185d0df8ed49
    terraform=f776c79bfd8ab9c2ddef36a2a2c27b8b44f9cd0ab56f7e6ce1e39e5884a985db
    uv=8c02faed8eca1fba99194a9ee56c4795ff78d894bb28559cc2898257d7a88fef
    shellcheck=67c620344c90f87fe229844d537bc45499c9e6bb93efeb136d0ccf05b6f51aed
    actionlint=325e971b6ba9bfa504672e29be93c24981eeb1c07576d730e9f7c8805afff0c6
    tflint=560da89aacf59389d4eb029730dd5b109b7288096c32f2726a0d9e783a5ea8eb
    trivy=fd74c0251b136a68532f1cdbe38c3a52c2da1b4f11b0b81f643babfbc36ca595 trivyarch=ARM64
    ;;
esac
fetch https://releases.hashicorp.com/terraform/1.17.3/terraform_1.17.3_linux_$arch.zip terraform.zip $terraform &
fetch $github/astral-sh/uv/releases/download/0.14.0/uv-$machine-unknown-linux-gnu.tar.gz uv.tar.gz $uv &
fetch $github/koalaman/shellcheck/releases/download/v0.12.0/shellcheck-v0.12.0.linux.$machine.tar.gz shellcheck.tar.gz $shellcheck &
fetch $github/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_linux_$arch.tar.gz actionlint.tar.gz $actionlint &
fetch $github/terraform-linters/tflint/releases/download/v0.64.0/tflint_linux_$arch.zip tflint.zip $tflint &
fetch $github/aquasecurity/trivy/releases/download/v0.77.0/trivy_0.77.0_Linux-$trivyarch.tar.gz trivy.tar.gz $trivy &
fetch $github/bufbuild/buf/releases/download/v1.76.0/buf-Linux-$machine buf $buf &
fetch https://registry.npmjs.org/agent-browser/-/agent-browser-0.36.0.tgz agent-browser.tgz 858a753760034d73c6bc17dd895f91141ef03c3fcca978348b378e26d2d617e4 &
fetch https://registry.npmjs.org/pnpm/-/pnpm-10.33.0.tgz pnpm.tgz bfcc1bcbad279b13a516c446a75b3c58b6904b45d57a1951411015e50b751a80 &
fetch https://files.pythonhosted.org/packages/py3/c/copier/$copier $copier 1d2135e282ff493f1ab6a65367adba7bede5afc66ed29481e81b30b5d5e534b9 &
GOBIN=$bin GOMAXPROCS=8 go install github.com/go-gremlins/gremlins/cmd/gremlins@v0.10.2 &
failed=
for job in $(jobs -p); do wait "$job" || failed=1; done
[[ -z $failed ]]
python3 -m zipfile -e terraform.zip terraform
python3 -m zipfile -e tflint.zip .
tar -xzf uv.tar.gz --strip-components=1
tar -xzf shellcheck.tar.gz --strip-components=1
tar -xzf actionlint.tar.gz actionlint
tar -xzf trivy.tar.gz trivy
install -m 755 terraform/terraform uv uvx shellcheck actionlint tflint trivy buf "$bin"
npm install --global --ignore-scripts --no-fund --no-audit --loglevel error ./agent-browser.tgz ./pnpm.tgz
UV_TOOL_DIR=/usr/local/lib/uv-tools UV_TOOL_BIN_DIR=$bin UV_PYTHON_PREFERENCE=only-system uv tool install --quiet --no-build --exclude-newer 2026-12-31 ./$copier
chmod 644 /usr/local/lib/uv-tools/.lock
browser=/usr/local/lib/node_modules/agent-browser/bin
chmod 755 $browser/agent-browser-linux-*
rm $bin/agent-browser
cat >$bin/agent-browser <<END
#!/bin/bash
browsers=("\$HOME"/.cache/ms-playwright/chromium-*/$chrome/chrome)
export AGENT_BROWSER_EXECUTABLE_PATH=\${AGENT_BROWSER_EXECUTABLE_PATH:-\${browsers[-1]}}
export AGENT_BROWSER_ARGS=\${AGENT_BROWSER_ARGS:---no-sandbox}
exec node $browser/agent-browser.js "\$@"
END
chmod 755 $bin/agent-browser
