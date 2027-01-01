param([string]$Root = 'D:/rlock')
$ErrorActionPreference = 'Stop'
$base = 'https://cloud-images.ubuntu.com/wsl/releases/24.04/current'
$image = 'ubuntu-noble-wsl-amd64-24.04lts.rootfs.tar.gz'
if (!(Split-Path $Root)) { throw 'Give -Root a folder of its own, not a drive.' }
$me = (whoami.exe /user /fo csv /nh | ConvertFrom-Csv -Header Name, Sid).Sid
function Assert-Owner($path) {
  $owner = (Get-Acl -LiteralPath $path).GetOwner([System.Security.Principal.SecurityIdentifier]).Value
  if ($me, 'S-1-5-18', 'S-1-5-32-544' -notcontains $owner) { throw "$path belongs to another account. Look at it, then move it away or choose another folder with -Root." }
}
if (!(Test-Path $Root)) { New-Item -Type Directory -Path $Root | Out-Null }
Assert-Owner $Root
icacls.exe $Root /reset | Out-Null
icacls.exe $Root /inheritance:r /grant:r "*${me}:(OI)(CI)F" '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' | Out-Null
if ($LASTEXITCODE -ne 0) { throw "Could not protect $Root." }
Get-ChildItem -LiteralPath $Root -Recurse -Force | ForEach-Object { Assert-Owner $_.FullName }
$sum = (curl.exe -fsSL "$base/SHA256SUMS" | Where-Object { $_.EndsWith(" $image") }).Split(' ')[0]
if ($sum.Length -ne 64) { throw 'Missing official checksum' }
curl.exe -fsSL --retry 3 "$base/$image" -o "$root/$image"
if ($LASTEXITCODE -ne 0 -or (Get-FileHash "$root/$image").Hash -ne $sum) { throw 'Invalid Ubuntu download' }
if (!(Test-Path "$root/ubuntu/ext4.vhdx")) { wsl.exe --import rlock "$Root/ubuntu" "$Root/$image" --version 2 }
wsl.exe -d rlock -u root -- uname -a
