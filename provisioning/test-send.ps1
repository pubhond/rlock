$ErrorActionPreference = 'Stop'
$temp = Join-Path ([IO.Path]::GetTempPath()) ([guid]::NewGuid())
$env:ProgramFiles = "$temp/programs"
$linux = "$temp/linux"
$null = New-Item -Type Directory -Force "$temp/bin", "$env:ProgramFiles/rlock", $linux
$onPc = "$temp/w"
"#!/bin/sh`ncat > '$onPc'" | Set-Content -NoNewline "$temp/bin/ssh"
chmod +x "$temp/bin/ssh"
$env:PATH = "$temp/bin$([IO.Path]::PathSeparator)$env:PATH"

function wsl { if ($args -contains '--cd' -and $args[$args.IndexOf('--cd') + 1] -ne '/home/rlock') { return }; [Convert]::ToBase64String([IO.File]::ReadAllBytes($onPc)) }
function wsl.exe {
  $global:LASTEXITCODE = 0
  if ($args -contains 'pkill') { $global:log += 'pkill'; return }
  $input | & sh -c ($args[-1] -replace '/usr/local/sbin', $linux)
  $global:LASTEXITCODE = $LASTEXITCODE
}
function fltmc.exe { $global:LASTEXITCODE = 0 }
function Get-ScheduledTask { [pscustomobject]@{ State = 'Ready' } }
function Start-ScheduledTask { $global:log += "start $args" }
function Same($got, $want, [string]$what) { if ("$($got -join '|')" -cne "$($want -join '|')") { throw "${what}: got '$($got -join '|')', want '$($want -join '|')'" } }

function Send {
  $said = & bash "$PSScriptRoot/send.sh" pc "$PSScriptRoot/update.ps1" -StartPs1 "@$PSScriptRoot/start.ps1" -StartSh "@$PSScriptRoot/start.sh" -Console "@$PSScriptRoot/console.py"
  if ($LASTEXITCODE -ne 0) { throw 'send.sh failed' }
  $said | Where-Object { $_.StartsWith('$') }
}

$global:log = @()
$typed = Send
if ($typed.Length -gt 250) { throw "the line to type has $($typed.Length) characters" }
Invoke-Expression $typed
foreach ($pair in @('start.sh', "$linux/start-rlock"), @('console.py', "$linux/rlock-console.py"), @('start.ps1', "$env:ProgramFiles/rlock/start.ps1")) {
  Same (Get-FileHash $pair[1]).Hash (Get-FileHash "$PSScriptRoot/$($pair[0])").Hash "the installed $($pair[0])"
}
Same $global:log @('pkill', 'start rlock-runner') 'the restart'

Remove-Item "$env:ProgramFiles/rlock/start.ps1", "$linux/start-rlock"
$global:log = @()
$typed = Send
Add-Content $onPc "Set-Content '$temp/ran' yes"
$answer = Invoke-Expression $typed
Same $answer 'w changed or is missing' 'the answer for a changed file'
Same $global:log @() 'what ran from a changed file'
foreach ($file in "$temp/ran", "$env:ProgramFiles/rlock/start.ps1", "$linux/start-rlock") { if (Test-Path $file) { throw "$file is there" } }
Remove-Item -Recurse -Force $temp
'Checked script delivery passed'
