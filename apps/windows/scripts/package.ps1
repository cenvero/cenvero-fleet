# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
# package.ps1 -Folder APPFOLDER -Version V -Architecture x64|arm64 -Output FOLDER:
# puts the content of the app's folder into fleet-app_V_windows_ARCH.zip, as the
# app's updater expects it.
param(
  [Parameter(Mandatory)][string]$Folder,
  [Parameter(Mandatory)][ValidatePattern("^\d+\.\d+\.\d+(-(alpha|beta|rc)\.\d+)?$")][string]$Version,
  [Parameter(Mandatory)][ValidateSet("x64", "arm64")][string]$Architecture,
  [Parameter(Mandatory)][string]$Output
)
$ErrorActionPreference = "Stop"
$Folder = (Resolve-Path $Folder).Path
foreach ($name in "FleetApp.exe", "fleet-setup.exe", "version.txt", "ThirdPartyNotices.txt") {
  if (-not (Test-Path "$Folder\$name" -PathType Leaf)) { throw "$name is missing in $Folder" }
}
$says = [IO.File]::ReadAllText("$Folder\version.txt")
if ($says -cne $Version) { throw "version.txt says $says, not $Version" }
# A program for another processor would be refused only by the computer it is sent to.
foreach ($name in "FleetApp.exe", "fleet-setup.exe") {
  $bytes = [IO.File]::ReadAllBytes("$Folder\$name")
  $machine = [BitConverter]::ToUInt16($bytes, [BitConverter]::ToInt32($bytes, 0x3C) + 4)
  if ($machine -ne $(if ($Architecture -eq "x64") { 0x8664 } else { 0xAA64 })) { throw "$name is not for $Architecture" }
}
if (Get-ChildItem $Folder -Recurse -Force | Where-Object { $_.Attributes -band [IO.FileAttributes]::ReparsePoint }) { throw "there is a link in $Folder" }

New-Item -ItemType Directory -Force $Output | Out-Null
$goName = if ($Architecture -eq "x64") { "amd64" } else { "arm64" }
$archive = Join-Path (Resolve-Path $Output).Path "fleet-app_${Version}_windows_$goName.zip"
Remove-Item $archive -Force -ErrorAction SilentlyContinue
[IO.Compression.ZipFile]::CreateFromDirectory($Folder, $archive, [IO.Compression.CompressionLevel]::Optimal, $false)
Write-Host ("{0} ({1:0} MB)" -f $archive, ((Get-Item $archive).Length / 1MB))
