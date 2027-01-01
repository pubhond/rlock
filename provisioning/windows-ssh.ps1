param(
  [Parameter(Mandatory)][ipaddress]$ListenAddress,
  [Parameter(Mandatory)][ipaddress]$ClientAddress,
  [Parameter(Mandatory)][ValidatePattern('^ssh-ed25519 [A-Za-z0-9+/=]+( [\w@.-]+)?$')][string]$PublicKey
)
$ErrorActionPreference = 'Stop'
fltmc.exe | Out-Null
if ($LASTEXITCODE -ne 0) { throw 'Open PowerShell with "Run as administrator" and run this again.' }
$rule = 'rlock-windows'
$dir = "$env:ProgramData\ssh"
$config = "$dir\sshd_config"
$keys = "$dir\administrators_authorized_keys"
$trusted = (whoami.exe /user /fo csv /nh | ConvertFrom-Csv -Header Name, Sid).Sid, 'S-1-5-18', 'S-1-5-32-544',
  'S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464', 'S-1-5-80-3847866527-469524349-687026318-516638107-1125189541'
function Assert-Protected {
  if (!(Test-Path $dir)) { return }
  foreach ($item in @(Get-Item -LiteralPath $dir -Force) + @(Get-ChildItem -LiteralPath $dir -Recurse -Force)) {
    if ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) { throw "$($item.FullName) is a link, and its target could change. Move it away and run this again." }
    $acl = Get-Acl -LiteralPath $item.FullName
    $writers = $acl.GetAccessRules($true, $true, [System.Security.Principal.SecurityIdentifier]) | Where-Object {
      "$($_.AccessControlType)" -eq 'Allow' -and ([int]$_.FileSystemRights -band 0x500D0156) -and $trusted + 'S-1-3-0', 'S-1-3-4' -notcontains $_.IdentityReference.Value
    }
    if ($writers -or $trusted -notcontains $acl.GetOwner([System.Security.Principal.SecurityIdentifier]).Value) {
      throw "$($item.FullName) belongs to another account or others can change it, so the SSH server cannot trust $dir. Look at it, run Stop-Service sshd if it runs, move $dir away and run this again."
    }
  }
}
Assert-Protected
if (!(Get-Service sshd -ErrorAction SilentlyContinue)) {
  Write-Host 'Installing the SSH server of Windows. This can take a few minutes.'
  Add-WindowsCapability -Online -Name OpenSSH.Server~~~~0.0.1.0 | Out-Null
  if (!(Get-Service sshd -ErrorAction SilentlyContinue)) { throw 'Windows needs a restart to finish installing the SSH server. Restart it and run this again.' }
}
Get-NetFirewallRule -Name 'OpenSSH-Server-In-TCP' -ErrorAction SilentlyContinue | Disable-NetFirewallRule
Get-NetFirewallRule -Name $rule -ErrorAction SilentlyContinue | Remove-NetFirewallRule
New-NetFirewallRule -Name $rule -DisplayName 'rlock Windows commands' -Direction Inbound -Action Allow -Protocol TCP -LocalPort 22 -LocalAddress $ListenAddress -RemoteAddress $ClientAddress | Out-Null
if (!(Test-Path $config)) { Start-Service sshd }
Assert-Protected
$before = @(Get-Content $config)
$wanted = 'PasswordAuthentication no', 'KbdInteractiveAuthentication no', 'PubkeyAuthentication yes'
$after = @($wanted) + @($before | Where-Object { $wanted -notcontains $_ })
if (!($after -match '^\s*AuthorizedKeysFile\s+__PROGRAMDATA__/ssh/administrators_authorized_keys')) {
  $after += 'Match Group administrators', '       AuthorizedKeysFile __PROGRAMDATA__/ssh/administrators_authorized_keys'
}
if (!(Test-Path "$config.before-rlock")) { Copy-Item $config "$config.before-rlock" }
$after | Set-Content $config -Encoding Ascii
$sshd = (Get-CimInstance Win32_Service -Filter "Name='sshd'").PathName.Trim('"')
& $sshd -t
if ($LASTEXITCODE -ne 0) {
  $before | Set-Content $config -Encoding Ascii
  throw 'The SSH server did not accept its new settings, so the old ones are back.'
}
$known = @(if (Test-Path $keys) { Get-Content $keys })
$line = "restrict $PublicKey"
if ($known -notcontains $line) { $known + $line | Set-Content $keys -Encoding Ascii }
icacls.exe $keys /inheritance:r /grant '*S-1-5-32-544:F' /grant '*S-1-5-18:F' | Out-Null
if ($LASTEXITCODE -ne 0) { throw 'Could not protect the file with the allowed key.' }
Set-Service sshd -StartupType Automatic
Restart-Service sshd
foreach ($try in 1..20) {
  $listening = Get-NetTCPConnection -LocalPort 22 -State Listen -ErrorAction SilentlyContinue
  if ($listening) { break }
  Start-Sleep -Milliseconds 500
}
if (!$listening) { throw 'The SSH server runs, but does not listen on port 22.' }
$env:USERNAME, (Get-Content "$dir\ssh_host_ed25519_key.pub") | wsl.exe -d rlock -u rlock --cd / -- tee /home/rlock/.cache/rlock/windows-ssh | Out-Null
if ($LASTEXITCODE -ne 0) { throw 'The connection is ready, but Linux did not get its details. Is the rlock window open?' }
Write-Host 'Done. Your own machine can now run commands on Windows.'
