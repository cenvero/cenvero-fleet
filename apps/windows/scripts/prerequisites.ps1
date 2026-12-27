# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
# prerequisites.ps1 -Folder APPFOLDER: looks for what the app would need that a new
# Windows does not have. Build machines have all of it, so starting the app there
# proves nothing; this reads which libraries every program file asks for.
param([Parameter(Mandatory)][string]$Folder)
$ErrorActionPreference = "Stop"
$Folder = (Resolve-Path $Folder).Path
$studio = & "${env:ProgramFiles(x86)}\Microsoft Visual Studio\Installer\vswhere.exe" -latest -products * -property installationPath
$dumpbin = (Get-ChildItem "$studio\VC\Tools\MSVC\*\bin\Hostx64\x64\dumpbin.exe" | Select-Object -Last 1).FullName
$files = Get-ChildItem $Folder -Recurse -File -Include *.exe, *.dll
$here = @{}
$files | ForEach-Object { $here[$_.Name] = $true }
$bad = 0
$wanted = @{}
$file = ""
foreach ($line in & $dumpbin /nologo /dependents $files.FullName) {
  if ($line -match "^Dump of file (.+)$") { $file = Split-Path $Matches[1] -Leaf }
  elseif ($line -match "^\s+(\S+\.(dll|drv))\s*$" -and -not $here[$Matches[1]]) { $wanted[$Matches[1].ToLowerInvariant()] += @($file) }
}
if ($wanted.Count -lt 5) { Write-Host "BAD  the list of libraries was not read"; $bad++ }
foreach ($name in $wanted.Keys | Sort-Object) {
  # The C++ runtime is a download of its own; the rest is a part of Windows when it is there without one.
  $system = $name -match "^(api|ext)-ms-" -or (Test-Path "$env:SystemRoot\System32\$name")
  if ($name -match "^(vcruntime|msvcp|concrt|vccorlib|vcomp|mfc|hostfxr|hostpolicy|coreclr)" -or -not $system) {
    Write-Host "BAD  $name is not in the folder, and a new Windows does not have it: $($wanted[$name] -join ', ')"
    $bad++
  }
}
$settings = Get-Content "$Folder\FleetApp.runtimeconfig.json" -Raw | ConvertFrom-Json
if ($settings.runtimeOptions.includedFrameworks.name -notcontains "Microsoft.NETCore.App") { Write-Host "BAD  .NET is not in the folder"; $bad++ }
if ($bad -eq 0) { Write-Host "ok   the app brings all it needs: $($files.Count) program files ask for nothing but $($wanted.Count) parts of Windows" }
Write-Host "note parts of Windows: $($wanted.Keys | Where-Object { $_ -notmatch "^(api|ext)-ms-" } | Sort-Object)"
# Not wrong, but some PCs start only what is signed.
$unsigned = @($files | Where-Object { (Get-AuthenticodeSignature $_.FullName).Status -eq "NotSigned" } | ForEach-Object Name)
Write-Host "note without a signature: $($unsigned -join ', ')"
exit [Math]::Min($bad, 1)
