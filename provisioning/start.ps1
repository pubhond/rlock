param([Parameter(Mandatory)][ipaddress]$ListenAddress)
$ErrorActionPreference = 'Stop'
$ip = ((wsl.exe -d rlock -u root --cd / -- hostname -I) -split ' ')[0].Trim()
if ($ip -notmatch '^172\.\d+\.\d+\.\d+$' -and $ip -notmatch '^192\.168\.\d+\.\d+$' -and $ip -notmatch '^10\.\d+\.\d+\.\d+$') { throw "Unexpected WSL address $ip" }
netsh interface portproxy add v4tov4 listenport=2222 listenaddress=$ListenAddress connectport=2222 connectaddress=$ip
if ($LASTEXITCODE -ne 0) { throw 'Failed to configure the runner port' }
if (!(Get-CimInstance -Namespace root/wmi -ClassName MSAcpi_ThermalZoneTemperature -ErrorAction SilentlyContinue)) {
  Write-Host 'Windows reports no processor temperature, so jobs keep all their threads when the PC is hot.'
}
$null = Start-Job {
  $start = New-Object System.Diagnostics.ProcessStartInfo
  $start.FileName = 'wsl.exe'
  $start.Arguments = '-d rlock -u rlock --cd / -- /home/rlock/.local/bin/rlock temperature'
  $start.UseShellExecute = $false
  $start.CreateNoWindow = $true
  $start.RedirectStandardInput = $true
  $start.RedirectStandardOutput = $true
  $start.RedirectStandardError = $true
  $folder = (Get-ChildItem HKCU:\Software\Microsoft\Windows\CurrentVersion\Lxss -ErrorAction SilentlyContinue | Get-ItemProperty | Where-Object DistributionName -eq 'rlock').BasePath
  $drive = if ($folder -match '([A-Za-z]):') { $Matches[1] } else { 'C' }
  while ($true) {
    $linux = [System.Diagnostics.Process]::Start($start)
    while (!$linux.HasExited) {
      $zones = Get-CimInstance -Namespace root/wmi -ClassName MSAcpi_ThermalZoneTemperature -ErrorAction SilentlyContinue
      if ($zones) {
        $highest = ($zones | Measure-Object -Property CurrentTemperature -Maximum).Maximum
        $linux.StandardInput.WriteLine([int]($highest / 10 - 273.15))
      }
      $free = (Get-PSDrive $drive -ErrorAction SilentlyContinue).Free
      if ($null -ne $free) { $linux.StandardInput.WriteLine("free $free") }
      Start-Sleep -Seconds 10
    }
    Start-Sleep -Seconds 30
  }
}
wsl.exe -d rlock -u root --cd / -- bash /usr/local/sbin/start-rlock
exit $LASTEXITCODE
