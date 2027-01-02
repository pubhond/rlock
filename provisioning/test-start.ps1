$ErrorActionPreference = 'Stop'
function wsl.exe {
  $state.log += if ($args -contains 'hostname') { 'address' } else { 'linux' }
  $global:LASTEXITCODE = 0
  if ($args -contains 'hostname') { '172.19.0.5 172.17.0.1' }
}
function netsh {
  $verb = $args[2]
  $state.log += $verb
  $global:LASTEXITCODE = 0
  if ($verb -eq 'delete') {
    if (!$state.rule) { $global:LASTEXITCODE = 1; 'The system cannot find the file specified.' }
    $state.rule = ''
    $state.open = $false
    return
  }
  if ($state.refuse) { $global:LASTEXITCODE = 1; return }
  $rule = $args[4..7] -join ' '
  if ($state.rule -ne $rule) { $state.open = $state.wait -le 0 }
  $state.rule = $rule
}
function Get-NetTCPConnection {
  param($LocalAddress, $LocalPort, $State)
  if ($global:state.open -and "$LocalAddress" -eq '192.0.2.10' -and $LocalPort -eq 2222 -and $State -eq 'Listen') { 'port' }
}
function Start-Sleep { $state.wait-- }
function Start-Job { }
function Start-Process {
  param($FilePath, $ArgumentList, [switch]$PassThru)
  $state.log += 'window'
  $state.window = "$FilePath $ArgumentList"
  $window = [pscustomobject]@{ HasExited = $state.closed }
  $window | Add-Member ScriptMethod Kill { $global:state.log += 'close' } -PassThru
}
function Get-CimInstance { 'zone' }
function Write-Host { $state.said += "$args" }
function Reset([string]$rule = '', [int]$wait = 0, [bool]$refuse = $false) { $global:state = @{ closed = $false; window = ''; log = @(); said = @(); rule = $rule; open = $false; wait = $wait; refuse = $refuse } }
function Start-Pc { & "$PSScriptRoot/start.ps1" -ListenAddress 192.0.2.10 }
function Same($got, $want, [string]$what) { if ("$($got -join '|')" -ne "$($want -join '|')") { throw "${what}: got '$($got -join '|')', want '$($want -join '|')'" } }

$same = 'listenport=2222 listenaddress=192.0.2.10 connectport=2222 connectaddress=172.19.0.5'
$old = 'listenport=2222 listenaddress=192.0.2.10 connectport=2222 connectaddress=172.19.0.9'

foreach ($rule in '', $old, $same) {
  Reset $rule
  Start-Pc
  Same $state.open $true "port open with the rule '$rule' from before"
  Same $state.rule $same "rule after '$rule'"
  Same $state.log[-3..-1] @('window', 'linux', 'close') 'last steps'
  Same ($state.window -like 'wsl.exe -d rlock -u rlock *rlock-console.py') $true 'window without messages'
}

Reset $same -wait 5
Start-Pc
Same $state.open $true 'port open when the network comes late'
Same $state.log[-2] 'linux' 'start of Linux when the network comes late'

Reset $same -wait 1000
Start-Pc
Same $state.open $false 'port without a network'
Same $state.log[-2] 'linux' 'start of Linux without a network'
Same ($state.window -like '*rlock-console.py "Windows does not open port 2222 on 192.0.2.10*"*') $true 'message in the window without a network'

Reset
$state.closed = $true
Start-Pc
Same $state.log[-2..-1] @('window', 'linux') 'last steps when the user closed the window'

Reset -refuse $true
$failed = ''
try { Start-Pc } catch { $failed = "$_" }
Same $failed 'Failed to configure the runner port' 'error when Windows refuses the rule'
Same ($state.log -contains 'linux') $false 'start of Linux after a refused rule'

'start.ps1 passed'
