param(
  [Parameter(Mandatory)][ipaddress]$ListenAddress,
  [Parameter(Mandatory)][ipaddress]$ClientAddress,
  [switch]$NoStart
)
$ErrorActionPreference = 'Stop'
$name = 'rlock-runner'
$dir = "$env:ProgramFiles\rlock"
New-Item -Type Directory -Path $dir -Force | Out-Null
Copy-Item "$PSScriptRoot\start.ps1" "$dir\start.ps1" -Force
if (!(Get-NetFirewallRule -Name $name -ErrorAction SilentlyContinue)) {
  New-NetFirewallRule -Name $name -DisplayName 'rlock Linux runner' -Direction Inbound -Action Allow -Protocol TCP -LocalPort 2222 -LocalAddress $ListenAddress -RemoteAddress $ClientAddress | Out-Null
}
$user = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
$action = New-ScheduledTaskAction -Execute 'powershell.exe' -Argument "-NoProfile -NonInteractive -WindowStyle Hidden -File `"$dir\start.ps1`" -ListenAddress $ListenAddress"
$principal = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Highest
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $user
$settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -ExecutionTimeLimit ([timespan]::Zero) -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
Register-ScheduledTask -TaskName $name -Action $action -Principal $principal -Trigger $trigger -Settings $settings -Force | Out-Null
if (!$NoStart) { Start-ScheduledTask -TaskName $name }
