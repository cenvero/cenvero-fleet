# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
# signing-test.ps1 -Folder APPFOLDER -Output FOLDER: signs a copy of the app and its
# installer, which goes to FOLDER, with a certificate made for this, and checks that
# only the same publisher can update a signed app. For build machines: for a moment
# Windows has to trust the certificates.
param([Parameter(Mandatory)][string]$Folder, [Parameter(Mandatory)][string]$Output)
$ErrorActionPreference = "Stop"
$work = Join-Path ([IO.Path]::GetTempPath()) ("fleet-signed-" + [Guid]::NewGuid().ToString("N").Substring(0, 6))
$bad = 0
function Check([string]$what, [bool]$good, [string]$detail) { if ($good) { Write-Host "ok   $what" } else { Write-Host "BAD  ${what}: $detail"; $script:bad++ } }
function Sign { $script:said = & "$PSScriptRoot\sign.ps1" @args 6>&1 | Out-String; $LASTEXITCODE }
$certificates = @()
try {
  Check "without a certificate the build goes on" ((Sign -Folder $Folder -Channel stable) -eq 0 -and $said.Contains("::notice::")) $said
  $env:SIGNING_REQUIRED = "true"
  Check "a beta, too, when signing is required" ((Sign -Folder $Folder -Channel beta) -eq 0) $said
  Check "but not a stable version" ((Sign -Folder $Folder -Channel stable) -eq 1) $said
  $env:SIGNING_REQUIRED = ""
  $env:AZURE_CLIENT_ID = "x"
  Check "half a configuration is an error" ((Sign -Check) -eq 1) $said
  $env:AZURE_CLIENT_ID = ""

  $ours = "FleetApp.exe", "FleetApp.dll", "Fleet.Core.dll", "fleet-setup.exe"
  foreach ($name in "none", "first", "renewed", "second") {
    New-Item -ItemType Directory "$work\$name" | Out-Null
    $ours | ForEach-Object { Copy-Item "$Folder\$_" "$work\$name" }
    if ($name -eq "none") { continue }
    $who = if ($name -eq "second") { "Fleet Test Two" } else { "Fleet Test One" }
    $certificate = New-SelfSignedCertificate -Type CodeSigningCert -Subject "CN=$who, O=$who, C=IS" -CertStoreLocation Cert:\CurrentUser\My
    $certificates += $certificate
    [IO.File]::WriteAllBytes("$work\certificate.cer", $certificate.RawData)
    Import-Certificate "$work\certificate.cer" -CertStoreLocation Cert:\LocalMachine\Root | Out-Null
    $env:SIGNING_THUMBPRINT = $certificate.Thumbprint
    & "$PSScriptRoot\sign.ps1" -Folder "$work\$name"
  }
  $env:SIGNING_THUMBPRINT = $certificates[0].Thumbprint
  Check "the certificate can be tried" ((Sign -Check) -eq 0) $said
  $env:FLEET_TEST_SIGNED = $work
  Push-Location "$PSScriptRoot\..\..\.."
  $log = go test -count=1 -v -run TestASignedAppIsOnlyReplacedByItsPublisher ./internal/appswap 2>&1 | Out-String
  Pop-Location
  Write-Host $log
  Check "a signed app is only replaced by one of its publisher" ($log -match "(?m)^--- PASS: TestASigned") ""

  Copy-Item $Folder "$work\app" -Recurse
  & "$PSScriptRoot\sign.ps1" -Folder "$work\app" -Channel stable
  $version = [IO.File]::ReadAllText("$work\app\version.txt")
  & "$PSScriptRoot\installer.ps1" -Folder "$work\app" -Version $version -Architecture x64 -Output $Output -Fast
  $setup = Get-AuthenticodeSignature "$Output\Fleet-$version-setup-x64.exe"
  Check "every program of the app is signed" (-not (Get-ChildItem "$work\app" -Recurse -File -Include *.exe, *.dll | Where-Object { (Get-AuthenticodeSignature $_.FullName).Status -ne "Valid" })) ""
  Check "the installer is signed" ($setup.Status -eq "Valid" -and $setup.SignerCertificate.Thumbprint -eq $certificates[0].Thumbprint -and $setup.TimeStamperCertificate) "$($setup.Status) $($setup.StatusMessage)"
}
finally {
  $env:SIGNING_THUMBPRINT = $env:SIGNING_REQUIRED = $env:AZURE_CLIENT_ID = $env:FLEET_TEST_SIGNED = ""
  foreach ($certificate in $certificates) { "Cert:\CurrentUser\My", "Cert:\LocalMachine\Root" | ForEach-Object { Remove-Item "$_\$($certificate.Thumbprint)" -ErrorAction SilentlyContinue } }
  Remove-Item -Recurse -Force $work -ErrorAction SilentlyContinue
}
exit [Math]::Min($bad, 1)
