# SPDX-License-Identifier: AGPL-3.0-or-later
# build.ps1 -Architecture x64|arm64 -Output FOLDER [-Tools FOLDER]: the app with
# all it needs in one folder. With -Tools also fleet and its agent, for the live test.
param(
  [ValidateSet("x64", "arm64")][string]$Architecture = "x64",
  [Parameter(Mandatory)][string]$Output,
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
    go build -trimpath -o "$tools\" ./cmd/fleet ./cmd/fleet-agent
    if ($LASTEXITCODE -ne 0) { throw "go build ended with $LASTEXITCODE" }
  }
  # Installs fleet where it is missing; the same Go code that updates fleet.
  $env:GOARCH = if ($architecture -eq "x64") { "amd64" } else { "arm64" }
  try { go build -trimpath -ldflags "-s -w" -o "$output\fleet-setup.exe" ./cmd/fleet-setup } finally { Remove-Item Env:GOARCH }
  if ($LASTEXITCODE -ne 0) { throw "go build ended with $LASTEXITCODE" }
}
dotnet publish "$PSScriptRoot\..\Fleet.App\Fleet.App.csproj" -c Release -r "win-$Architecture" -p:Platform=$Architecture -o $Output
$status = $LASTEXITCODE
Receive-Job $go -Wait -AutoRemoveJob
if ($status -ne 0) { exit $status }
Write-Host ("{0:0} MB in {1}" -f ((Get-ChildItem $Output -Recurse -File | Measure-Object Length -Sum).Sum / 1MB), $Output)
