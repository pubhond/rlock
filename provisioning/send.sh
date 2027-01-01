#!/bin/bash
set -euo pipefail
if (($# < 2)); then
  echo "usage: $0 HOST SCRIPT.ps1 [ARGUMENT | -NAME @FILE]..." >&2
  exit 2
fi
host=$1 script=$2
shift 2
file=$(mktemp)
trap 'rm -f "$file"' EXIT
{
  echo '& {'
  cat "$script"
  printf '}'
  for arg; do
    if [[ $arg == @* ]]; then arg="'$(base64 <"${arg#@}" | tr -d '\n')'"; fi
    printf ' %s' "$arg"
  done
  echo
} >"$file"
ssh "$host" 'cat > w' <"$file"
if command -v shasum >/dev/null; then sum=$(shasum -a 256 "$file"); else sum=$(sha256sum "$file"); fi
cat <<END
Type this in an administrator PowerShell on the PC:

\$b=[Convert]::FromBase64String((wsl -d rlock -u rlock --cd /home/rlock base64 -w0 w)); if((Get-FileHash -InputStream ([IO.MemoryStream]\$b)).Hash -like '${sum:0:16}*'){iex([Text.Encoding]::UTF8.GetString(\$b))}else{'w changed or is missing'}
END
