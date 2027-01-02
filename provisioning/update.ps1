param(
  [Parameter(Mandatory)][string]$StartPs1,
  [Parameter(Mandatory)][string]$StartSh,
  [Parameter(Mandatory)][string]$Console
)
$ErrorActionPreference = 'Stop'
fltmc.exe | Out-Null
if ($LASTEXITCODE -ne 0) { throw 'Open PowerShell with "Run as administrator" and run this again.' }
foreach ($file in @($StartSh, '755', '/usr/local/sbin/start-rlock'), @($Console, '644', '/usr/local/sbin/rlock-console.py')) {
  $data, $mode, $path = $file
  $data | wsl.exe -d rlock -u root --cd / --exec sh -c "base64 -di > $path.new && chmod $mode $path.new && mv $path.new $path"
  if ($LASTEXITCODE -ne 0) { throw "Could not install $path." }
}
[IO.File]::WriteAllBytes("$env:ProgramFiles/rlock/start.ps1", [Convert]::FromBase64String($StartPs1))
wsl.exe -d rlock -u root --cd / -- pkill -f ^sshd:./usr/sbin/sshd.-D
while ((Get-ScheduledTask rlock-runner).State -eq 'Running') { Start-Sleep -Milliseconds 200 }
$action = (Get-ScheduledTask rlock-runner).Actions[0]
if ($action.Arguments -notmatch '-WindowStyle Hidden') {
  $action.Arguments = "-WindowStyle Hidden $($action.Arguments)"
  Set-ScheduledTask -TaskName rlock-runner -Action $action | Out-Null
}
Start-ScheduledTask rlock-runner
Write-Host 'Done. The rlock window opens again.'
