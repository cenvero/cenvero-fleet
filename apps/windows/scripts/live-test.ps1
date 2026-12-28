# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
# live-test.ps1 -App FleetApp.exe -Tools FOLDER -Output FOLDER -Part NAME: uses the app
# against a real daemon with three real agents on this machine (see
# LiveTest.cs): two run on Windows, and one in a small Linux system in WSL, as
# only that has a shell for the terminal. Everything is in a temporary folder.
param([Parameter(Mandatory)][string]$App, [Parameter(Mandatory)][string]$Tools, [Parameter(Mandatory)][string]$Output, [ValidateSet("", "servers", "files")][string]$Part = "")
$ErrorActionPreference = "Stop"
# In the user's own folder: the app does not start a fleet that others could change.
$work = Join-Path ([IO.Path]::GetTempPath()) ("fleet-live-" + [Guid]::NewGuid().ToString("N").Substring(0, 6))
New-Item -ItemType Directory "$work\bin" | Out-Null
New-Item -ItemType Directory -Force $Output | Out-Null
Copy-Item "$Tools\fleet.exe", "$Tools\fleet-agent.exe" "$work\bin"
$env:FLEET_PROGRAM = "$work\bin\fleet.exe"
$env:FLEET_CONFIG_DIR = "$work\config"
$env:FLEET_LIVE = $Output
# One half of it, so that both can run side by side; without it all of it.
$env:FLEET_LIVE_PART = $Part
$env:FLEET_LIVE_PIDS = "$work\pids"

# WSL 1 shares the network of the computer and needs no virtual machine.
$linux = $false
$system = "fleet-live"
try {
  Invoke-WebRequest "https://dl-cdn.alpinelinux.org/alpine/v3.25/releases/x86_64/alpine-minirootfs-3.25.1-x86_64.tar.gz" -OutFile "$work\alpine.tar.gz"
  if ((Get-FileHash "$work\alpine.tar.gz").Hash -ne "b1382140c8e6c1b83d2aa7a1e2f1ea96d049110e9e75f79ea64af63ec0fa5a53") { throw "the Linux system is not the expected one" }
  $said = wsl --import $system "$work\wsl" "$work\alpine.tar.gz" --version 1 2>&1
  if ($LASTEXITCODE -ne 0) { throw ("$said" -replace "`0") }
  Copy-Item "$Tools\fleet-agent-linux" "$work\bin"
  $drive = "/mnt/" + $work.Substring(0, 1).ToLowerInvariant() + $work.Substring(2).Replace("\", "/")
  wsl -d $system -- sh -c "cp '$drive/bin/fleet-agent-linux' /root/fleet-agent && chmod 755 /root/fleet-agent"
  if ($LASTEXITCODE -ne 0) { throw "the agent could not be copied" }
  $linux = $true
  # For adding a server over SSH; OpenSSH needs a sandbox that WSL 1 does not have. A development build of fleet takes the agent that lies next to it.
  $password = [Guid]::NewGuid().ToString("N")
  wsl -d $system -- sh -c "apk add -q --no-cache dropbear && mkdir -p /etc/dropbear && echo 'root:$password' | chpasswd 2>/dev/null"
  if ($LASTEXITCODE -eq 0) {
    Copy-Item "$Tools\fleet-agent-linux" "$work\bin\fleet-agent"
    $ssh = Start-Process wsl.exe -PassThru -WindowStyle Hidden -ArgumentList "-d", $system, "--", "/usr/sbin/dropbear", "-F", "-E", "-R", "-p", "127.0.0.1:22340" -RedirectStandardError "$work\ssh.log" -RedirectStandardOutput "$work\ssh.out"
    Add-Content "$work\pids" $ssh.Id
    $env:FLEET_LIVE_SSH = "22340"
    $env:FLEET_LIVE_PASSWORD = $password
  }
  else { Write-Host "no SSH server here" }
}
catch { Write-Host "no Linux server here: $_" }
$env:FLEET_LIVE_LINUX = if ($linux) { "1" } else { "" }

$servers = Start-ThreadJob -ArgumentList $work, $linux, $system, $drive {
  param($work, $linux, $system, $drive)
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
    if ($linux -and $name -eq "web-01") {
      wsl -d $system -- sh -c "cp '$drive/authorized' /root/authorized && chmod 600 /root/authorized"
      $start = [Diagnostics.ProcessStartInfo]::new("wsl.exe")
      $arguments = "-d", $system, "--", "/root/fleet-agent", "serve", "--mode", "direct", "--listen", "127.0.0.1:$port", "--host-key", "/root/host", "--authorized-keys", "/root/authorized"
    }
    else {
      $start = [Diagnostics.ProcessStartInfo]::new("$work\bin\fleet-agent.exe")
      $arguments = "serve", "--mode", "direct", "--listen", "127.0.0.1:$port", "--host-key", "$work\host-$name", "--authorized-keys", "$work\authorized"
    }
    $arguments | ForEach-Object { $start.ArgumentList.Add($_) }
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
  & "$PSScriptRoot\watched.ps1" -Seconds 840 -Program $App
  $status = $LASTEXITCODE
}
finally {
  if ($status -ne 0) {
    Write-Host "== adding the servers"
    Receive-Job $servers -ErrorAction Continue
    Write-Host "== SSH"
    Get-Content "$work\ssh.log" -ErrorAction SilentlyContinue
    Write-Host "== daemon"
    Get-ChildItem "$work\config\logs", "$work\config\data" -Filter *.log -ErrorAction SilentlyContinue | ForEach-Object { Write-Host $_.Name; Get-Content $_.FullName -Tail 40 }
  }
  & "$work\bin\fleet.exe" stop 2>&1 | Out-Null
  Get-Content "$work\pids" -ErrorAction SilentlyContinue | ForEach-Object { Stop-Process -Id $_ -Force -ErrorAction SilentlyContinue }
  if ($linux) { wsl --unregister $system | Out-Null }
  Start-Sleep 1
  Remove-Item -Recurse -Force $work -ErrorAction SilentlyContinue
}
exit $status
