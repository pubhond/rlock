$ErrorActionPreference = 'Stop'
$me = 'S-1-5-21-1-2-3-1001'
$other = 'S-1-5-21-1-2-3-1002'
$image = 'ubuntu-noble-wsl-amd64-24.04lts.rootfs.tar.gz'
function whoami.exe { "`"pc\someone`",`"$me`"" }
function icacls.exe { $state.log += "icacls $args"; $global:LASTEXITCODE = 0 }
function wsl.exe {
  if ($args -contains 'true') { $global:LASTEXITCODE = [int]!$state.there; return }
  $state.log += "wsl $args"
  $global:LASTEXITCODE = if ($args -contains '--import') { $state.code } else { 0 }
}
function curl.exe {
  $global:LASTEXITCODE = 0
  if ($args -contains '-o') { $state.log += 'download'; [IO.File]::WriteAllText($args[-1], 'image'); return }
  $hash = (Get-FileHash -InputStream ([IO.MemoryStream][Text.Encoding]::ASCII.GetBytes('image'))).Hash.ToLower()
  "$hash $image"
}
function Get-Acl {
  param($LiteralPath)
  $owner = $state.owners[(Split-Path $LiteralPath -Leaf)]
  if (!$owner) { $owner = $me }
  [pscustomobject]@{ Sid = $owner } | Add-Member -PassThru ScriptMethod GetOwner { [pscustomobject]@{ Value = $this.Sid } }
}
function Reset([hashtable]$owners = @{}) {
  $global:root = Join-Path ([IO.Path]::GetTempPath()) "rlock-$([guid]::NewGuid())"
  $global:state = @{ owners = $owners; log = @(); there = $false; code = 0 }
}
function Import([string]$Folder = $root) { & "$PSScriptRoot/import.ps1" -Root $Folder }
function Fails([scriptblock]$run, [string]$with) { try { & $run } catch { if ("$_" -like "*$with*") { return }; throw "failed with '$_', expected '$with'" }; throw "did not fail with '$with'" }
function Same($got, $want, [string]$what) { if ("$($got -join '|')" -ne "$($want -join '|')") { throw "${what}: got '$($got -join '|')', want '$($want -join '|')'" } }
function Imported { @($state.log -like 'wsl --import*').Count }
function Access { "icacls $root /reset", "icacls $root /inheritance:r /grant:r *${me}:(OI)(CI)F *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F" }

Reset
Import
Same $state.log[0..2] (@(Access) + 'download') 'access before anything is stored'
Same (Imported) 1 'imports'

Reset
$null = New-Item -Type Directory $root
Import
Same $state.log[0..1] (Access) 'access of a folder that was there'

Reset
$global:state.owners[(Split-Path $root -Leaf)] = $other
$null = New-Item -Type Directory $root
Fails { Import } 'belongs to another account'
Same $state.log @() 'changes to the folder of another account'

foreach ($planted in $image, 'ubuntu') {
  Reset @{ $planted = $other }
  $null = New-Item -Type Directory -Force "$root/$planted"
  Fails { Import } 'belongs to another account'
  Same ($state.log -like 'download') @() "downloads next to $planted of another account"
  Same (Imported) 0 "imports next to $planted of another account"
}

foreach ($place in 'ubuntu', '.') {
  Reset
  $state.there = $true
  $null = New-Item -Type Directory -Force "$root/$place"
  'disk' | Set-Content "$root/$place/ext4.vhdx"
  Import
  Same $state.log (@(Access) + 'wsl -d rlock -u root uname -a') "work on a PC that was set up before, with its disk in $place"
}

Reset
$state.there = $true
Fails { Import } 'another folder'
if (Test-Path $root) { throw 'made a second folder' }

Reset
$state.code = 1
Fails { Import } 'could not import'

Reset
$null = New-Item -Type Directory "$root-real"
$null = New-Item -Type SymbolicLink -Path $root -Target "$root-real"
Fails { Import } 'is a link'
Same $state.log @() 'changes behind a link'

Reset
Fails { Import 'D:/' } 'not a drive'
'Import checks passed'
