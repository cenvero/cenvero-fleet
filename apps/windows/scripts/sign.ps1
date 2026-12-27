# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
# sign.ps1 -Folder APPFOLDER [-Channel stable|beta|alpha]: signs the programs in the
#   app's folder that nobody has signed, between build.ps1 and package.ps1. Those are
#   our own, and libraries that our build has compiled for a faster start.
# sign.ps1 -File FILE: signs one file; for the installer and its uninstaller.
# sign.ps1 -Check: signs nothing of ours, but tries whether it could.
# sign.ps1 -Ready: ends with status 0 when a certificate is configured, else with 3.
#
# The key of a certificate that Windows trusts may not be in a file any more. So
# this uses one of two things from the environment:
#
#   ARTIFACT_SIGNING_ENDPOINT, ARTIFACT_SIGNING_ACCOUNT, ARTIFACT_SIGNING_PROFILE,
#   AZURE_TENANT_ID and AZURE_CLIENT_ID: the signing service of Microsoft. GitHub
#   vouches for the job, so there is no password.
#
#   SIGNING_THUMBPRINT: a certificate in the user's store, whose key is on a token
#   or in a cloud that has put it there with a program of its own.
#
# Without either it says so and goes on, unless SIGNING_REQUIRED is "true" and the
# version is a stable one.
param([string]$Folder, [string]$Channel, [string]$File, [switch]$Check, [switch]$Ready)
$ErrorActionPreference = "Stop"
$service = "ARTIFACT_SIGNING_ENDPOINT", "ARTIFACT_SIGNING_ACCOUNT", "ARTIFACT_SIGNING_PROFILE", "AZURE_TENANT_ID", "AZURE_CLIENT_ID"
$missing = @($service | Where-Object { -not [Environment]::GetEnvironmentVariable($_) })
$configured = $env:SIGNING_THUMBPRINT -or -not $missing
if (-not $configured -and $missing.Count -lt $service.Count) { Write-Host "::error::some settings for signing are missing: $missing"; exit 1 }
if ($Ready) { exit $(if ($configured) { 0 } else { 3 }) }
if (-not $configured) {
  if ($Channel -eq "stable" -and $env:SIGNING_REQUIRED -eq "true") { Write-Host "::error::a stable app must be signed, and no certificate is configured"; exit 1 }
  Write-Host "::notice::no certificate is configured: the Windows app is not signed, and Windows warns about an unknown publisher"
  exit 0
}

$work = Join-Path $(if ($env:RUNNER_TEMP) { $env:RUNNER_TEMP } else { [IO.Path]::GetTempPath() }) "fleet-signing"
New-Item -ItemType Directory -Force $work | Out-Null
$signtool = Get-ChildItem "${env:ProgramFiles(x86)}\Windows Kits\10\bin\10.*\x64\signtool.exe" | Sort-Object { [version]$_.Directory.Parent.Name } | Select-Object -Last 1
if (-not $signtool) { throw "signtool.exe of the Windows SDK is missing" }

function Get-Certificate {
  if ($env:SIGNING_THUMBPRINT) { return "/sha1", $env:SIGNING_THUMBPRINT }
  $version = "1.0.151"
  $client = "$work\client-$version"
  if (-not (Test-Path $client)) {
    Invoke-WebRequest "https://www.nuget.org/api/v2/package/Microsoft.ArtifactSigning.Client/$version" -OutFile "$client.zip"
    if ((Get-FileHash "$client.zip").Hash -ne "35375a4bc4e1102da729fc3d8d9925f774c3baae6b8b7ff6398d948ca9ab0d8a") { throw "the client of the signing service is not the expected one" }
    Expand-Archive "$client.zip" $client
  }
  # Valid for some minutes only, so there is a new one every time.
  if (-not $env:ACTIONS_ID_TOKEN_REQUEST_URL) { throw "the job needs the permission id-token: write" }
  $answer = Invoke-RestMethod "$env:ACTIONS_ID_TOKEN_REQUEST_URL&audience=api://AzureADTokenExchange" -Headers @{ Authorization = "Bearer $env:ACTIONS_ID_TOKEN_REQUEST_TOKEN" }
  $env:AZURE_FEDERATED_TOKEN_FILE = "$work\token"
  [IO.File]::WriteAllText($env:AZURE_FEDERATED_TOKEN_FILE, $answer.value)
  @{
    Endpoint = $env:ARTIFACT_SIGNING_ENDPOINT; CodeSigningAccountName = $env:ARTIFACT_SIGNING_ACCOUNT; CertificateProfileName = $env:ARTIFACT_SIGNING_PROFILE
    ExcludeCredentials = "EnvironmentCredential", "ManagedIdentityCredential", "SharedTokenCacheCredential", "VisualStudioCredential", "VisualStudioCodeCredential", "AzureCliCredential", "AzurePowerShellCredential", "AzureDeveloperCliCredential", "InteractiveBrowserCredential"
  } | ConvertTo-Json | Set-Content "$work\account.json"
  "/dlib", "$client\bin\x64\Azure.CodeSigning.Dlib.dll", "/dmdf", "$work\account.json"
}

function Set-Signature([string[]]$files) {
  try {
    $certificate = Get-Certificate
    # With a time stamp the signature is good for longer than the certificate. Its server is sometimes busy.
    for ($try = 1; ; $try++) {
      & $signtool sign /q /fd SHA256 /tr "http://timestamp.acs.microsoft.com" /td SHA256 @certificate @files
      if ($LASTEXITCODE -eq 0) { break }
      if ($try -eq 3) { throw "signing failed" }
      Start-Sleep (10 * $try)
    }
  }
  finally { Remove-Item "$work\token" -ErrorAction SilentlyContinue }
  & $signtool verify /q /pa /all /tw @files
  if ($LASTEXITCODE -ne 0) { throw "Windows does not accept the signature" }
}

if ($Check) {
  $probe = "$work\probe.exe"
  Copy-Item "$env:SystemRoot\System32\where.exe" $probe
  Set-Signature $probe
  Remove-Item $probe
  Write-Host "the certificate signs, and Windows accepts it"
}
elseif ($File) { Set-Signature (Resolve-Path $File).Path }
elseif ($Folder) {
  $files = @(Get-ChildItem $Folder -Recurse -File -Include *.exe, *.dll | Where-Object { (Get-AuthenticodeSignature $_.FullName).Status -eq "NotSigned" } | ForEach-Object FullName)
  if (-not $files) { throw "everything in $Folder has a signature already" }
  Set-Signature $files
  Write-Host "$($files.Count) files signed by $((Get-AuthenticodeSignature "$Folder\FleetApp.exe").SignerCertificate.Subject)"
}
else { throw "nothing to sign was named" }
