set -euo pipefail
bin=$(cd "$(dirname "$0")" && pwd)
temp=$(mktemp -d)
trap 'rm -rf "$temp"' EXIT
root=$temp/root served=$temp/served
mkdir -p "$temp/bin" "$served" "$temp/make/go/bin" "$temp/make/node/bin"

cat > "$temp/bin/curl" <<'CURL'
#!/bin/bash
url= out=
while (($#)); do
  case $1 in
    -o) out=$2; shift ;;
    --retry) shift ;;
    http*) url=$1 ;;
  esac
  shift
done
echo "$url" >> "$SERVED/asked"
sum() { sha256sum "$SERVED/$1" | cut -d' ' -f1; }
case $url in
  *mode=json*) printf '[{"files":[{"filename":"%s","sha256":"%s"}]}]' go1.27.5.linux-amd64.tar.gz "$(sum go.tar.gz)" ;;
  *SHASUMS256.txt) printf '%s  %s\n' "$(sum node.tar.xz)" node-v26.15.1-linux-x64.tar.xz ;;
  *go.dev*) cp "$SERVED/go.tar.gz" "$out" ;;
  *nodejs.org*) cp "$SERVED/node.tar.xz" "$out" ;;
  *) exit 1 ;;
esac
CURL
chmod +x "$temp/bin/curl"

echo go1.27.5 > "$temp/make/go/VERSION"
printf '#!/bin/sh\necho go version go1.27.5\n' > "$temp/make/go/bin/go"
printf '#!/bin/sh\necho v26.15.1\n' > "$temp/make/node/bin/node"
chmod +x "$temp/make/go/bin/go" "$temp/make/node/bin/node"
tar -czf "$served/go.tar.gz" -C "$temp/make" go
tar -cJf "$served/node.tar.xz" -C "$temp/make" node

sed -n '/^appendWindowsPath=false$/,/^go version$/p' "$bin/ubuntu.sh" | sed "1,2d;\$d;s|/opt|$root/opt|g;s|/usr/local|$root/usr/local|g" > "$temp/part"
test -s "$temp/part"
install_tools() {
  : > "$served/asked"
  SERVED=$served PATH="$temp/bin:$root/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin" bash -c "set -euo pipefail; $(cat "$1")" > "$temp/log" 2>&1
}
fresh() {
  rm -rf "$root"
  mkdir -p "$root/opt" "$root/usr/local/bin"
}

fresh
if install_tools "$temp/part"; then echo "installed archives that do not have the checksums of the script" >&2; exit 1; fi
test ! -e "$root/opt/go"
test ! -e "$root/usr/local/bin/node"

for tool in go node; do
  file=$(ls "$served/$tool".tar.*)
  sed "s/${tool}sum=[0-9a-f]*/${tool}sum=$(sha256sum "$file" | cut -d' ' -f1)/" "$temp/part" > "$temp/next"
  mv "$temp/next" "$temp/part"
done
fresh
install_tools "$temp/part"
test "$("$root/usr/local/bin/go" version)" = "go version go1.27.5"
test "$("$root/usr/local/bin/node" --version)" = v26.15.1

install_tools "$temp/part"
test ! -s "$served/asked"

printf '#!/bin/sh\necho v26.0.0\n' > "$root/usr/local/bin/node"
echo go1.26.0 > "$root/opt/go/VERSION"
touch "$root/opt/go/old"
install_tools "$temp/part"
test "$("$root/usr/local/bin/node" --version)" = v26.15.1
test ! -e "$root/opt/go/old"
echo "Tool download checks passed"
