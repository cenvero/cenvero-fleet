# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
# notices.ps1 -Folder APPFOLDER -Architecture x64|arm64: writes the licences of
# everything the app's folder holds into ThirdPartyNotices.txt there. They are
# taken from the very packages the build has used; one that is missing is an error.
param([Parameter(Mandatory)][string]$Folder, [Parameter(Mandatory)][ValidateSet("x64", "arm64")][string]$Architecture)
$ErrorActionPreference = "Stop"
$root = (Resolve-Path "$PSScriptRoot\..\..\..").Path
$packages = if ($env:NUGET_PACKAGES) { $env:NUGET_PACKAGES } else { "$HOME\.nuget\packages" }
$text = [Text.StringBuilder]::new("The parts that this app is made with, and their licences`n")

function Add-Part([string]$name, [string[]]$files) {
  $null = $text.Append("`n$('=' * 78)`n$name`n$('=' * 78)`n")
  foreach ($file in $files) { $null = $text.Append("`n" + [IO.File]::ReadAllText($file).Trim() + "`n") }
}
# The version that was used, as the build has written it down.
$used = (Get-Content "$PSScriptRoot\..\Fleet.App\obj\project.assets.json" -Raw | ConvertFrom-Json -AsHashtable).libraries.Keys
function Get-Package([string]$name, [string[]]$files) {
  $key = @($used | Where-Object { $_ -like "$name/*" })
  if ($key.Count -ne 1) { throw "$name is not used, or more than once: $key" }
  $dir = Join-Path $packages $key[0].ToLowerInvariant()
  Add-Part ($key[0].Replace("/", " ")) ($files | ForEach-Object { (Resolve-Path (Join-Path $dir $_)).Path })
}

$runtime = Get-ChildItem "$packages\microsoft.netcore.app.runtime.win-$Architecture" -Directory | Sort-Object { [version]($_.Name -replace "-.*") } | Select-Object -Last 1
Add-Part ".NET $($runtime.Name)" (Get-ChildItem $runtime.FullName -File | Where-Object { $_.Name -in "LICENSE.TXT", "THIRD-PARTY-NOTICES.TXT" } | ForEach-Object FullName)
Get-Package "Microsoft.WindowsAppSDK.WinUI" "license.txt", "NOTICE.txt"
Get-Package "Microsoft.WindowsAppSDK.Foundation" "license.txt"
Get-Package "Microsoft.WindowsAppSDK.InteractiveExperiences" "license.txt"
Get-Package "Microsoft.Web.WebView2" "LICENSE.txt"
# The package only names its licence; the text is that of its source.
$null = $text.Append(@"

$('=' * 78)
Microsoft.Graphics.Win2D ($(@($used | Where-Object { $_ -like "Microsoft.Graphics.Win2D/*" })[0].Split("/")[1]))
$('=' * 78)

Copyright (c) Microsoft Corporation. All rights reserved.
The package is under the terms at http://www.microsoft.com/web/webpi/eula/eula_win2d_10012014.htm;
its source, at https://github.com/microsoft/Win2D, is under the MIT License:

Permission is hereby granted, free of charge, to any person obtaining a copy of this software and
associated documentation files (the "Software"), to deal in the Software without restriction,
including without limitation the rights to use, copy, modify, merge, publish, distribute,
sublicense, and/or sell copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all copies or
substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED, INCLUDING BUT
NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND
NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM,
DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT
OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.
"@)
$vendor = "$root\internal\webui\assets\vendor"
Add-Part "xterm.js (the terminal)" "$vendor\LICENSE-xterm"
Add-Part "xterm.js, fit addon" "$vendor\LICENSE-xterm-addon-fit"

# fleet-setup.exe is written in Go.
Push-Location $root
try {
  $env:GOOS = "windows"
  Add-Part "Go $((go env GOVERSION).Substring(2)) (fleet-setup.exe)" (Join-Path (go env GOROOT) "LICENSE")
  $modules = go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}|{{.Version}}|{{.Dir}}{{end}}{{end}}' ./cmd/fleet-setup | Where-Object { $_ } | Sort-Object -Unique
  if ($LASTEXITCODE -ne 0) { throw "go list ended with $LASTEXITCODE" }
  foreach ($module in $modules) {
    $path, $version, $dir = $module.Split("|")
    $files = @(Get-ChildItem $dir -File | Where-Object { $_.Name -match "^(LICEN[SC]E|COPYING|NOTICE)" } | ForEach-Object FullName)
    if ($files.Count -eq 0) { throw "$path has no licence file" }
    Add-Part "$path $version (fleet-setup.exe)" $files
  }
}
finally { Remove-Item Env:GOOS; Pop-Location }
[IO.File]::WriteAllText("$Folder\ThirdPartyNotices.txt", $text.ToString().ReplaceLineEndings("`r`n"))
Write-Host "licences: $([Math]::Round($text.Length / 1KB)) KB, $($modules.Count) Go modules"
