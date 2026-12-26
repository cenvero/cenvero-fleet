# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
# build.ps1 -Architecture x64|arm64 -Output FOLDER [-Version X.Y.Z[-beta.N]] [-Tools FOLDER]:
# the app with all it needs in one folder, and its version in version.txt. With
# -Tools also fleet and its agent, for the live test.
param(
  [ValidateSet("x64", "arm64")][string]$Architecture = "x64",
  [Parameter(Mandatory)][string]$Output,
  [ValidatePattern("^(\d+\.\d+\.\d+(-beta\.\d+)?)?$")][string]$Version,
  [string]$Tools
)
$ErrorActionPreference = "Stop"
$root = Resolve-Path "$PSScriptRoot\..\..\.."
New-Item -ItemType Directory -Force $Output | Out-Null

# Go and .NET at the same time.
$go = Start-ThreadJob -ArgumentList $root, $Architecture, $Output, $Tools {
  param($root, $architecture, $output, $tools)
  Set-Location $root
  $env:CGO_ENABLED = "0"
  if ($tools) {
    New-Item -ItemType Directory -Force $tools | Out-Null
    go build -trimpath -o "$tools\" ./cmd/fleet ./cmd/fleet-agent 2>&1 | ForEach-Object { "$_" }
    if ($LASTEXITCODE -ne 0) { throw "go build ended with $LASTEXITCODE" }
    $env:GOOS = "linux" # for a server that has a shell
    try { go build -trimpath -o "$tools\fleet-agent-linux" ./cmd/fleet-agent 2>&1 | ForEach-Object { "$_" } } finally { Remove-Item Env:GOOS }
    if ($LASTEXITCODE -ne 0) { throw "go build ended with $LASTEXITCODE" }
  }
  # Installs fleet where it is missing; the same Go code that updates fleet.
  $env:GOARCH = if ($architecture -eq "x64") { "amd64" } else { "arm64" }
  try { go build -trimpath -ldflags "-s -w" -o "$output\fleet-setup.exe" ./cmd/fleet-setup 2>&1 | ForEach-Object { "$_" } } finally { Remove-Item Env:GOARCH }
  if ($LASTEXITCODE -ne 0) { throw "go build ended with $LASTEXITCODE" }
}
dotnet publish "$PSScriptRoot\..\Fleet.App\Fleet.App.csproj" -c Release -r "win-$Architecture" -p:Platform=$Architecture @(if ($Version) { "-p:Version=$Version" }) -o $Output
$status = $LASTEXITCODE
Receive-Job $go -Wait -AutoRemoveJob
if ($status -ne 0) { exit $status }
# The updater reads it, and refuses an archive without it. It is what the program itself says.
$built = (Get-Item "$Output\FleetApp.exe").VersionInfo.ProductVersion
if ($Version -and $built -cne $Version) { throw "the program says it is version $built, not $Version" }
[IO.File]::WriteAllText("$Output\version.txt", $built)
Write-Host ("{0:0} MB in {1}" -f ((Get-ChildItem $Output -Recurse -File | Measure-Object Length -Sum).Sum / 1MB), $Output)
Get-ChildItem $Output -Recurse -File | Sort-Object Length -Descending | Select-Object -First 25 | ForEach-Object { Write-Host ("  {0,6:0.0} MB {1}" -f ($_.Length / 1MB), $_.FullName.Substring((Resolve-Path $Output).Path.Length + 1)) }
Get-ChildItem $Output -Directory | ForEach-Object { Write-Host ("  {0,6:0.0} MB {1}\" -f ((Get-ChildItem $_ -Recurse -File | Measure-Object Length -Sum).Sum / 1MB), $_.Name) }
