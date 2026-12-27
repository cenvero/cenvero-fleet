# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
# installer.ps1 -Folder APPFOLDER -Version V -Architecture x64|arm64 -Output FOLDER [-Fast]:
# makes Fleet-V-setup-ARCH.exe, which people download, from the app's folder
# (../installer/Fleet.iss). Signed when sign.ps1 has a certificate. -Fast is for
# tests: quicker, but larger.
param(
  [Parameter(Mandatory)][string]$Folder,
  [Parameter(Mandatory)][ValidatePattern("^\d+\.\d+\.\d+(-(alpha|beta|rc)\.\d+)?$")][string]$Version,
  [Parameter(Mandatory)][ValidateSet("x64", "arm64")][string]$Architecture,
  [Parameter(Mandatory)][string]$Output,
  [switch]$Fast
)
$ErrorActionPreference = "Stop"
$Folder = (Resolve-Path $Folder).Path
$says = [IO.File]::ReadAllText("$Folder\version.txt")
if ($says -cne $Version) { throw "version.txt says $says, not $Version" }
New-Item -ItemType Directory -Force $Output | Out-Null
$Output = (Resolve-Path $Output).Path

# Always the same Inno Setup, not the one that happens to be on the machine.
$inno = "7.1.1"
$tools = Join-Path $(if ($env:RUNNER_TEMP) { $env:RUNNER_TEMP } else { [IO.Path]::GetTempPath() }) "inno-setup-$inno"
if (-not (Test-Path "$tools\ISCC.exe")) {
  Invoke-WebRequest "https://github.com/jrsoftware/issrc/releases/download/is-$($inno.Replace('.', '_'))/innosetup-$inno-x64.exe" -OutFile "$tools.exe"
  if ((Get-FileHash "$tools.exe").Hash -ne "8a5a6711c3766a6e5fb74f280ba0e3551e719ce94538d901fdbd1f8f9920b3f0") { throw "Inno Setup is not the expected one" }
  $setup = Start-Process "$tools.exe" -Wait -PassThru -ArgumentList "/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART", "/CURRENTUSER", "/PORTABLE=1", "/DIR=`"$tools`""
  if ($setup.ExitCode -ne 0 -or -not (Test-Path "$tools\ISCC.exe")) { throw "Inno Setup could not be unpacked: $($setup.ExitCode)" }
}

$arguments = "/Q", "/DVersion=$Version", "/DNumbers=$($Version -replace '-.*').0", "/DArchitecture=$Architecture", "/DFolder=$Folder", "/DOutput=$Output"
if ($Fast) { $arguments += "/DFast" }
& "$PSScriptRoot\sign.ps1" -Ready
$status = $LASTEXITCODE
if ($status -eq 0) { $arguments += "/DSigned", "/Sfleet=`$q$((Get-Process -Id $PID).Path)`$q -NoProfile -File `$q$PSScriptRoot\sign.ps1`$q -File `$f" }
elseif ($status -ne 3) { exit $status }
& "$tools\ISCC.exe" @arguments "$PSScriptRoot\..\installer\Fleet.iss"
if ($LASTEXITCODE -ne 0) { throw "Inno Setup ended with $LASTEXITCODE" }
$made = Get-Item "$Output\Fleet-$Version-setup-$Architecture.exe"
Write-Host ("{0} ({1:0} MB)" -f $made.FullName, ($made.Length / 1MB))
