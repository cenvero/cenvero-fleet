# SPDX-License-Identifier: AGPL-3.0-or-later
# live-test.ps1 -App FleetApp.exe -Tools FOLDER -Output FOLDER: uses the app
# against a real daemon with three real agents on this machine (see
# LiveTest.cs). Everything is in a temporary folder.
param([Parameter(Mandatory)][string]$App, [Parameter(Mandatory)][string]$Tools, [Parameter(Mandatory)][string]$Output)
$ErrorActionPreference = "Stop"
# In the user's own folder: the app does not start a fleet that others could change.
$work = Join-Path ([IO.Path]::GetTempPath()) ("fleet-live-" + [Guid]::NewGuid().ToString("N").Substring(0, 6))
New-Item -ItemType Directory "$work\bin" | Out-Null
New-Item -ItemType Directory -Force $Output | Out-Null
Copy-Item "$Tools\fleet.exe", "$Tools\fleet-agent.exe" "$work\bin"
$env:FLEET_PROGRAM = "$work\bin\fleet.exe"
$env:FLEET_CONFIG_DIR = "$work\config"
$env:FLEET_LIVE = $Output
$env:FLEET_LIVE_PIDS = "$work\pids"

$servers = Start-ThreadJob -ArgumentList $work {
  param($work)
  function fleet { & "$work\bin\fleet.exe" @args 2>&1 | ForEach-Object { "$_" }; "fleet $args -> $LASTEXITCODE" }
  while (-not (Get-ChildItem "$work\config\keys\*.pub" -ErrorAction SilentlyContinue)) { Start-Sleep -Milliseconds 200 }
  Start-Sleep 4 # the app shows that it has no servers yet
  [IO.File]::WriteAllText("$work\authorized", ((Get-ChildItem "$work\config\keys\*.pub" | ForEach-Object { [IO.File]::ReadAllText($_.FullName).Trim() }) -join "`n") + "`n")
  $config = "$work\config\config.toml"
  [IO.File]::WriteAllText($config, ([IO.File]::ReadAllText($config) -replace "(?m)^(\s*metrics_poll_interval\s*=\s*).*$", '$1"5s"'))
  fleet stop # the app has to start it again
  $port = 22320
  foreach ($name in "db-01", "web-01", "stage-01") {
    $port++
    $start = [Diagnostics.ProcessStartInfo]::new("$work\bin\fleet-agent.exe")
    "serve", "--mode", "direct", "--listen", "127.0.0.1:$port", "--host-key", "$work\host-$name", "--authorized-keys", "$work\authorized" | ForEach-Object { $start.ArgumentList.Add($_) }
    $start.UseShellExecute = $false
    $start.CreateNoWindow = $true
    # So that the same command has another answer on each of them.
    $start.Environment["FLEET_LIVE_NAME"] = $name
    $agent = [Diagnostics.Process]::Start($start)
    Add-Content "$work\pids" $agent.Id
    for ($i = 0; $i -lt 50; $i++) {
      $probe = [Net.Sockets.TcpClient]::new()
      try { $probe.Connect("127.0.0.1", $port); break } catch { Start-Sleep -Milliseconds 100 } finally { $probe.Dispose() }
    }
    fleet server add $name 127.0.0.1 --mode direct --port $port --no-agent
    $group = if ($name.StartsWith("stage")) { "staging" } else { "prod" }
    fleet tag $name "env=$group" "role=$($name.Split('-')[0])"
  }
}
$status = 1
try {
  & "$PSScriptRoot\watched.ps1" -Seconds 420 -Program $App
  $status = $LASTEXITCODE
}
finally {
  if ($status -ne 0) {
    Write-Host "== adding the servers"
    Receive-Job $servers -ErrorAction Continue
    Write-Host "== daemon"
    Get-ChildItem "$work\config\logs", "$work\config\data" -Filter *.log -ErrorAction SilentlyContinue | ForEach-Object { Write-Host $_.Name; Get-Content $_.FullName -Tail 40 }
  }
  & "$work\bin\fleet.exe" stop 2>&1 | Out-Null
  Get-Content "$work\pids" -ErrorAction SilentlyContinue | ForEach-Object { Stop-Process -Id $_ -Force -ErrorAction SilentlyContinue }
  Start-Sleep 1
  Remove-Item -Recurse -Force $work -ErrorAction SilentlyContinue
}
exit $status
