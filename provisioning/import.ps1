param([string]$Root = 'D:/rlock')
$ErrorActionPreference = 'Stop'
$base = 'https://cloud-images.ubuntu.com/wsl/releases/24.04/current'
$image = 'ubuntu-noble-wsl-amd64-24.04lts.rootfs.tar.gz'
New-Item -Type Directory -Path $root -Force | Out-Null
$sum = (curl.exe -fsSL "$base/SHA256SUMS" | Where-Object { $_.EndsWith(" $image") }).Split(' ')[0]
if ($sum.Length -ne 64) { throw 'Missing official checksum' }
curl.exe -fsSL --retry 3 "$base/$image" -o "$root/$image"
if ($LASTEXITCODE -ne 0 -or (Get-FileHash "$root/$image").Hash -ne $sum) { throw 'Invalid Ubuntu download' }
if (!(Test-Path "$root/ubuntu/ext4.vhdx")) { wsl.exe --import rlock "$Root/ubuntu" "$Root/$image" --version 2 }
wsl.exe -d rlock -u root -- uname -a
