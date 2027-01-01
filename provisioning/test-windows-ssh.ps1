$ErrorActionPreference = 'Stop'
$key = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeKeyForThisTestOnly mac'
$defaults = '#Port 22', '#PasswordAuthentication yes', 'AuthorizedKeysFile .ssh/authorized_keys', 'Match Group administrators', '       AuthorizedKeysFile __PROGRAMDATA__/ssh/administrators_authorized_keys'
$other = 'S-1-5-21-1-2-3-1002'
function whoami.exe { '"pc\someone","S-1-5-21-1-2-3-1001"' }
function Get-Acl {
  param($LiteralPath)
  $set = $state.acls[(Split-Path $LiteralPath -Leaf)]
  $owner = 'S-1-5-32-544'
  $rules = @(@('S-1-5-18', 2032127), @('S-1-5-11', 1179817), @('S-1-3-0', 268435456), @($other, 2032127, 'Deny'))
  if ($set.owner) { $owner = $set.owner }
  if ($set.rule) { $rules += , $set.rule }
  $all = foreach ($rule in $rules) { [pscustomobject]@{ IdentityReference = [pscustomobject]@{ Value = $rule[0] }; FileSystemRights = $rule[1]; AccessControlType = if ($rule[2]) { $rule[2] } else { 'Allow' } } }
  [pscustomobject]@{ Sid = $owner; Rules = $all } |
    Add-Member -PassThru ScriptMethod GetOwner { [pscustomobject]@{ Value = $this.Sid } } |
    Add-Member -PassThru ScriptMethod GetAccessRules { $this.Rules }
}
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
  $global:state = @{ notAdmin = 0; refuses = 0; installed = $false; needsRestart = $false; running = $false; rules = @{ 'OpenSSH-Server-In-TCP' = 'on' }; log = @(); sent = @(); acls = @{} }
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

$planted = @{
  'a folder of another account' = @{ ssh = @{ owner = $other } }
  'settings of another account' = @{ sshd_config = @{ owner = $other } }
  'a key file that users can write' = @{ administrators_authorized_keys = @{ rule = @('S-1-5-32-545', 2) } }
  'a folder where everybody may add files' = @{ ssh = @{ rule = @('S-1-5-11', 1073741824) } }
  'a host key that another may take over' = @{ 'ssh_host_ed25519_key.pub' = @{ rule = @($other, 524288) } }
}
foreach ($case in $planted.GetEnumerator()) {
  Reset @{ installed = $true }
  $null = New-Item -Type Directory -Force "$env:ProgramData/ssh"
  $defaults | Set-Content "$env:ProgramData/ssh/sshd_config"
  'ssh-ed25519 HOSTKEY host' | Set-Content "$env:ProgramData/ssh/ssh_host_ed25519_key.pub"
  'ssh-ed25519 OTHER somebody' | Set-Content "$env:ProgramData/ssh/administrators_authorized_keys"
  $state.acls = $case.Value
  Fails { Setup } 'belongs to another account or others can change it'
  Same (Read-Settings) $defaults "settings with $($case.Key)"
  Same $state.running $false "server with $($case.Key)"
  Same $state.rules['rlock-windows'] $null "rules with $($case.Key)"
}
Reset
$null = New-Item -Type Directory -Force "$env:ProgramData/ssh"
$state.acls = @{ ssh = @{ owner = $other } }
Fails { Setup } 'belongs to another account or others can change it'
Same $state.log @() 'work with a folder that was there first'
Same (Test-Path "$env:ProgramData/ssh/sshd_config") $false 'a server started in that folder'
Reset
$null = New-Item -Type Directory -Force "$env:ProgramData/elsewhere"
$null = New-Item -Type SymbolicLink -Path "$env:ProgramData/ssh" -Target "$env:ProgramData/elsewhere"
Fails { Setup } 'is a link'
Same $state.log @() 'work with a folder that is a link'
Reset
$state.acls = @{ sshd_config = @{ owner = $other } }
Fails { Setup } 'belongs to another account or others can change it'
Same (Read-Settings) $defaults 'settings that appeared with another owner'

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
