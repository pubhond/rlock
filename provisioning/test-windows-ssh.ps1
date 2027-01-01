$ErrorActionPreference = 'Stop'
$key = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeKeyForThisTestOnly mac'
$defaults = '#Port 22', '#PasswordAuthentication yes', 'AuthorizedKeysFile .ssh/authorized_keys', 'Match Group administrators', '       AuthorizedKeysFile __PROGRAMDATA__/ssh/administrators_authorized_keys'
function fltmc.exe { $global:LASTEXITCODE = $state.notAdmin }
function icacls.exe { $state.log += "icacls $args"; $global:LASTEXITCODE = 0 }
function wsl.exe { $state.sent = @($input); $global:LASTEXITCODE = 0 }
function sshd-stand-in { $global:LASTEXITCODE = $state.refuses }
function Get-Service { if ($state.installed) { 'sshd' } }
function Add-WindowsCapability { $state.log += 'install'; $state.installed = !$state.needsRestart }
function Get-CimInstance { [pscustomobject]@{ PathName = '"sshd-stand-in"' } }
function Get-NetTCPConnection { if ($state.running) { 'listening' } }
function Get-NetFirewallRule { param($Name, $ErrorAction) if ($state.rules[$Name]) { [pscustomobject]@{ Name = $Name } } }
function Disable-NetFirewallRule { process { $state.rules[$_.Name] = 'off' } }
function Remove-NetFirewallRule { process { $state.rules.Remove($_.Name) } }
function New-NetFirewallRule { param($Name, $DisplayName, $Direction, $Action, $Protocol, $LocalPort, $LocalAddress, $RemoteAddress) $state.rules[$Name] = "$LocalPort $LocalAddress from $RemoteAddress" }
function Set-Service { $state.log += "set $args" }
function Restart-Service { $state.running = $true; $state.log += 'restart' }
function Start-Service {
  if ($state.rules['OpenSSH-Server-In-TCP'] -eq 'on') { throw 'started while open to everyone' }
  $null = New-Item -Type Directory -Force "$env:ProgramData/ssh"
  $defaults | Set-Content "$env:ProgramData/ssh/sshd_config"
  'ssh-ed25519 HOSTKEY host' | Set-Content "$env:ProgramData/ssh/ssh_host_ed25519_key.pub"
}
function Reset([hashtable]$with = @{}) {
  $env:ProgramData = Join-Path ([IO.Path]::GetTempPath()) ([guid]::NewGuid())
  $env:USERNAME = 'someone'
  $global:state = @{ notAdmin = 0; refuses = 0; installed = $false; needsRestart = $false; running = $false; rules = @{ 'OpenSSH-Server-In-TCP' = 'on' }; log = @(); sent = @() }
  foreach ($k in $with.Keys) { $state[$k] = $with[$k] }
}
function Setup([string]$PublicKey = $key) { & ([scriptblock]::Create((Get-Content -Raw "$PSScriptRoot/windows-ssh.ps1"))) -ListenAddress 192.0.2.30 -ClientAddress 192.0.2.10 -PublicKey $PublicKey 6>$null }
function Fails([scriptblock]$run, [string]$with) { try { & $run } catch { if ("$_" -like "*$with*") { return }; throw "failed with '$_', expected '$with'" }; throw "did not fail with '$with'" }
function Same($got, $want, [string]$what) { if ("$($got -join '|')" -ne "$($want -join '|')") { throw "${what}: got '$($got -join '|')', want '$($want -join '|')'" } }
function Read-Settings { Get-Content "$env:ProgramData/ssh/sshd_config" }
function Read-Keys { Get-Content "$env:ProgramData/ssh/administrators_authorized_keys" }
$wanted = 'PasswordAuthentication no', 'KbdInteractiveAuthentication no', 'PubkeyAuthentication yes'

Reset
Setup
Same (Read-Settings) ($wanted + $defaults) 'settings of a new install'
Same (Read-Keys) "restrict $key" 'keys of a new install'
Same $state.rules['OpenSSH-Server-In-TCP'] 'off' 'the rule that is open to everyone'
Same $state.rules['rlock-windows'] '22 192.0.2.30 from 192.0.2.10' 'the rule for the other machine'
Same $state.sent @('someone', 'ssh-ed25519 HOSTKEY host') 'details sent to Linux'
Setup
Same (Read-Settings) ($wanted + $defaults) 'settings after a second time'
Same (Read-Keys) "restrict $key" 'keys after a second time'
Same (Get-Content "$env:ProgramData/ssh/sshd_config.before-rlock") $defaults 'copy of the first settings'

Reset @{ installed = $true; rules = @{} }
Start-Service
'PasswordAuthentication yes', 'AuthorizedKeysFile .ssh/authorized_keys' | Set-Content "$env:ProgramData/ssh/sshd_config"
'ssh-ed25519 OTHER somebody' | Set-Content "$env:ProgramData/ssh/administrators_authorized_keys"
Setup
Same (Read-Settings) ($wanted + 'PasswordAuthentication yes' + 'AuthorizedKeysFile .ssh/authorized_keys' + $defaults[3..4]) 'settings of an existing install'
Same (Read-Keys) @('ssh-ed25519 OTHER somebody', "restrict $key") 'keys of an existing install'
if ($state.log -contains 'install') { throw 'installed the server again' }

Reset @{ refuses = 1 }
Fails { Setup } 'the old ones are back'
Same (Read-Settings) $defaults 'settings the server refused'
Same $state.running $false 'server with refused settings'

Reset @{ notAdmin = 1 }
Fails { Setup } 'Run as administrator'
Same $state.rules['OpenSSH-Server-In-TCP'] 'on' 'rules without administrator rights'
Reset @{ needsRestart = $true }
Fails { Setup } 'needs a restart'
Reset
Fails { Setup 'ssh-ed25519 AAAA mac; calc' } 'does not match'
'Windows connection checks passed'
