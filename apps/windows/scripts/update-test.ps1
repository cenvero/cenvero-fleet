# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
# update-test.ps1 -Archive ZIP: the last part of an update, with the real app. It
# unpacks the archive twice, as the app and as a newer version beside it, and
# starts the app. That has to end, change places with the new one, and come back.
param([Parameter(Mandatory)][string]$Archive)
$ErrorActionPreference = "Stop"
$work = Join-Path ([IO.Path]::GetTempPath()) ("fleet-update-" + [Guid]::NewGuid().ToString("N").Substring(0, 6))
$app = "$work\Fleet"
$env:FLEET_UPDATE_TEST = "$work\log"
$bad = 0
function Check([string]$what, [bool]$good, [string]$detail) { if ($good) { Write-Host "ok   $what" } else { Write-Host "BAD  ${what}: $detail"; $script:bad++ } }
try {
  foreach ($folder in $app, "$app.next") { [IO.Compression.ZipFile]::ExtractToDirectory($Archive, $folder) }
  $before = [IO.File]::ReadAllText("$app\version.txt")
  [IO.File]::WriteAllText("$app.next\version.txt", "9.9.9")
  Set-Location $app # like somebody who starts it from its own folder in a terminal
  $first = Start-Process "$app\FleetApp.exe" -PassThru
  Set-Location $PSScriptRoot
  $lines = @()
  for ($i = 0; $i -lt 60 -and $lines.Count -lt 2; $i++) { Start-Sleep 1; $lines = @(Get-Content "$work\log" -ErrorAction SilentlyContinue) }
  Check "the first version finds the update" ($lines[0] -ceq "$before Installed") "$lines"
  Check "the new version is started" ($lines.Count -eq 2 -and $lines[1].StartsWith("9.9.9 ")) "$lines"
  Check "the first version has ended" $first.HasExited ""
  Start-Sleep 3
  Check "it is in the place of the old one" ([IO.File]::ReadAllText("$app\version.txt") -ceq "9.9.9") ""
  Check "nothing is left beside it" ((Get-ChildItem $work -Directory).Count -eq 1) "$((Get-ChildItem $work).Name)"
}
finally {
  Get-Process FleetApp, fleet-setup -ErrorAction SilentlyContinue | Where-Object { $_.Path -and $_.Path.StartsWith($work) } | Stop-Process -Force
  Start-Sleep 1
  Remove-Item -Recurse -Force $work -ErrorAction SilentlyContinue
}
exit [Math]::Min($bad, 1)
