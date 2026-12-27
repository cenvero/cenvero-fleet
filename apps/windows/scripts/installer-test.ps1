# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
# installer-test.ps1 -Setup FILE -Output FOLDER [-NoKeyboard]: installs the app for this user, uses
# and updates it, installs over it and removes it. Pictures of the installer go to
# FOLDER, unless the machine has no desktop to press keys on. For build machines: an
# installed app would be removed.
param([Parameter(Mandatory)][string]$Setup, [Parameter(Mandatory)][string]$Output, [switch]$NoKeyboard)
$ErrorActionPreference = "Stop"
$Setup = (Resolve-Path $Setup).Path
New-Item -ItemType Directory -Force $Output | Out-Null
$local = [Environment]::GetFolderPath("LocalApplicationData")
$root = "$local\Programs\FleetApp"
$app = "$root\app"
$settings = "$local\Fleet\App"
$link = "$([Environment]::GetFolderPath("Programs"))\Fleet.lnk"
$entry = "HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\{242A1CF2-1AE2-4E7F-B56A-18FFFD8FF3A3}_is1"
$log = "$env:TEMP\fleet-installer.log"
$version = (Get-Item $Setup).VersionInfo.ProductVersion.Trim()
$silent = "/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART", "/LOG=`"$log`""
$bad = 0
function Check([string]$what, [bool]$good, [string]$detail) { if ($good) { Write-Host "ok   $what" } else { Write-Host "BAD  ${what}: $detail"; $script:bad++ } }
# Its exit code. Start-Process -Wait would also wait for the app that the installer opens.
function Run([string]$program, [string[]]$arguments) {
  $process = Start-Process $program -PassThru -ArgumentList $arguments
  $null = $process.Handle # without this the exit code is lost
  if (-not $process.WaitForExit(180000)) { $process.Kill(); return "none, it hangs" }
  $process.ExitCode
}
function Install { Run $Setup ($silent + $args) }
function InFolder { "$((Get-ChildItem $root -Force -ErrorAction SilentlyContinue).Name | Sort-Object)" }
function Entry { Get-ItemProperty $entry -ErrorAction SilentlyContinue }
# The app's process, once it has a window.
function Opened([int]$not = 0) {
  for ($i = 0; $i -lt 60; $i++) {
    $found = Get-Process FleetApp -ErrorAction SilentlyContinue | Where-Object { $_.Id -ne $not -and $_.Path -eq "$app\FleetApp.exe" -and $_.MainWindowHandle -ne 0 } | Select-Object -First 1
    if ($found) { return $found }
    Start-Sleep -Milliseconds 500
  }
}
function Close-App { Run "$app\FleetApp.exe" "--quit" }
# What Windows has noted about the notifications of the app.
function Noted {
  $classes = "HKCU:\Software\Classes"
  $names = @(Get-ChildItem "$classes\AppUserModelId" -ErrorAction SilentlyContinue | Where-Object { $_.PSChildName -like "*FleetApp*" -or $_.GetValue("DisplayName") -eq "Fleet" })
  $starters = @(Get-ChildItem "$classes\CLSID" -ErrorAction SilentlyContinue | Where-Object { "$($_.OpenSubKey("LocalServer32")?.GetValue(''))".Contains("FleetApp.exe") })
  @($names + $starters | ForEach-Object { $_.Name })
}
Add-Type -AssemblyName System.Windows.Forms, System.Drawing
function Picture([string]$name) {
  Start-Sleep 1
  $area = [Windows.Forms.Screen]::PrimaryScreen.Bounds
  $picture = [Drawing.Bitmap]::new($area.Width, $area.Height)
  [Drawing.Graphics]::FromImage($picture).CopyFromScreen($area.Location, [Drawing.Point]::Empty, $area.Size)
  $picture.Save("$Output\$name.png")
}
$shell = New-Object -ComObject WScript.Shell
# Waits for a window with this title and presses a key in it.
function Press([string]$title, [string]$key, [string]$picture) {
  for ($i = 0; $i -lt 60; $i++) {
    if ($shell.AppActivate($title)) { Picture $picture; $shell.AppActivate($title) | Out-Null; $shell.SendKeys($key); Start-Sleep 1; return $true }
    Start-Sleep -Milliseconds 500
  }
  Picture "$picture-missing"
  $false
}
function Show-Log { if (Test-Path $log) { Get-Content $log -Tail 40 } }

# What belongs to fleet, and has to be there at the end as it was.
$others = "$local\Programs\fleet\fleet.exe", "$local\Cenvero Fleet\config.toml"
$made = @($others | Where-Object { -not (Test-Path $_) })
foreach ($file in $made) { New-Item -ItemType Directory -Force (Split-Path $file) | Out-Null; [IO.File]::WriteAllText($file, "of fleet") }
try {
  $status = Install
  Check "the app is installed without a question" ($status -eq 0 -and (Test-Path "$app\FleetApp.exe")) "status $status"
  if ($status -ne 0) { Show-Log; exit 1 }
  Check "in a folder of its own" ((InFolder) -eq "app uninstall") (InFolder)
  $menu = $shell.CreateShortcut($link)
  Check "it is in the Start menu" ((Test-Path $link) -and $menu.TargetPath -eq "$app\FleetApp.exe") $menu.TargetPath
  $now = Entry
  $size = (Get-ChildItem $app -Recurse -File | Measure-Object Length -Sum).Sum / 1KB
  Check "and under installed apps, with name and version" ($now.DisplayName -eq "Fleet" -and $now.DisplayVersion -eq $version -and $now.Publisher -eq "Fleet") "$($now.DisplayName) $($now.DisplayVersion) $($now.Publisher)"
  Check "with its icon and size" ((Test-Path $now.DisplayIcon) -and [Math]::Abs($now.EstimatedSize - $size) -lt $size / 20) "$($now.DisplayIcon) $($now.EstimatedSize) of $size"
  $uninstaller = "$root\uninstall\unins000.exe"
  Check "and an uninstaller" ($now.UninstallString -eq "`"$uninstaller`"" -and (Test-Path $uninstaller)) $now.UninstallString
  $signer = (Get-AuthenticodeSignature $Setup).SignerCertificate.Thumbprint
  if ($signer) { Check "that is signed like the installer" ((Get-AuthenticodeSignature $uninstaller).SignerCertificate.Thumbprint -eq $signer) "" }

  Start-Process $link
  $first = Opened
  Check "the app opens from there" ([bool]$first) "$(Get-Process FleetApp -ErrorAction SilentlyContinue | ForEach-Object Path)"
  Start-Sleep 3
  $status = Install
  Check "installing again works while it is open" ($status -eq 0 -and (InFolder) -eq "app uninstall") "status $status, $(InFolder)"
  if ($status -ne 0) { Show-Log }
  $second = Opened $first.Id
  Check "the open app has made room, and is open again" ($first.HasExited -and $second) ""
  $status = Close-App
  Check "it ends when it is asked to" ($status -eq 2 -and $second.HasExited) "status $status"
  $status = Close-App
  Check "and nothing happens when it is not open" ($status -eq 0) "status $status"

  # The app's own update; its download is left out.
  Copy-Item $app "$app.next" -Recurse
  [IO.File]::WriteAllText("$app.next\version.txt", "9.9.9")
  & "$PSScriptRoot\record.ps1" -App $app -Version "9.9.9" | Out-Null
  $env:FLEET_UPDATE_TEST = "$env:TEMP\fleet-installed-update"
  Remove-Item $env:FLEET_UPDATE_TEST -ErrorAction SilentlyContinue
  Start-Process "$app\FleetApp.exe"
  $lines = @()
  for ($i = 0; $i -lt 60 -and $lines.Count -lt 2; $i++) { Start-Sleep 1; $lines = @(Get-Content $env:FLEET_UPDATE_TEST -ErrorAction SilentlyContinue) }
  Start-Sleep 3
  Remove-Item $env:FLEET_UPDATE_TEST -ErrorAction SilentlyContinue
  $env:FLEET_UPDATE_TEST = ""
  Check "the app updates itself where it was installed" ($lines.Count -eq 2 -and $lines[1].StartsWith("9.9.9 ") -and (InFolder) -eq "app uninstall") "$lines, $(InFolder)"
  $now = Entry
  Check "and the entry under installed apps follows" ($now.DisplayVersion -eq "9.9.9" -and $now.VersionMajor -eq 9 -and $now.VersionMinor -eq 9) "$($now.DisplayVersion)"
  Check "the uninstaller is still there" (Test-Path $uninstaller) ""
  $status = Install
  Check "an older installer changes nothing" ($status -ne 0 -and (Entry).DisplayVersion -eq "9.9.9" -and [IO.File]::ReadAllText("$app\version.txt") -eq "9.9.9") "status $status"
  $status = Install "/ALLOWOLDER"
  Check "unless that is wanted" ($status -eq 0 -and (Entry).DisplayVersion -eq $version -and [IO.File]::ReadAllText("$app\version.txt") -eq $version) "status $status, $((Entry).DisplayVersion)"

  # In use, but not by the app: what was there has to stay whole.
  $held = [IO.File]::Open("$app\version.txt", "Open", "Read", "None")
  $status = Install
  $held.Dispose()
  Check "with a file in use the installed app stays as it was" ($status -ne 0 -and (InFolder) -eq "app uninstall" -and (Test-Path "$app\FleetApp.exe")) "status $status, $(InFolder)"

  Start-Process "$app\FleetApp.exe"
  $third = Opened
  Start-Sleep 3
  # Windows shows no notifications of apps on build machines, so nothing is noted there.
  # Then these are the notes that the Windows App SDK makes elsewhere.
  if ((Noted).Count -eq 0) {
    Write-Host "note the app has registered no notifications here; the test does it"
    $id, $starter = 1..2 | ForEach-Object { [Guid]::NewGuid().ToString("B") }
    $classes = "HKCU:\Software\Classes"
    $null = New-Item -Force "$classes\AppUserModelId\$("$app\FleetApp.exe".Replace("\", "."))" | New-ItemProperty -Name NotificationGUID -Value $id
    $null = New-Item -Force "$classes\AppUserModelId\$id" | New-ItemProperty -Name DisplayName -Value "Fleet"
    $null = New-ItemProperty "$classes\AppUserModelId\$id" -Name CustomActivator -Value $starter
    $null = New-Item -Force "$classes\CLSID\$starter\LocalServer32" -Value "`"$app\FleetApp.exe`" ----AppNotificationActivated:"
  }
  Check "Windows knows about its notifications" ((Noted).Count -eq 3) "$(Noted)"
  New-Item -ItemType Directory -Force "$settings\terminal", "$settings\finish", "$root\.fleet-update-1", "$app.old" | Out-Null
  $status = Run $uninstaller $silent
  # A copy of the uninstaller does the rest: first its own folder goes, then what the app can make again.
  for ($i = 0; $i -lt 20 -and ((Test-Path $root) -or (Test-Path "$settings\terminal") -or (Test-Path "$settings\app.log")); $i++) { Start-Sleep -Milliseconds 500 }
  Check "it is removed while it is open" ($status -eq 0 -and $third.HasExited) "status $status"
  Check "with its folder" (-not (Test-Path $root)) (InFolder)
  Check "its entries in the Start menu and under installed apps" (-not (Test-Path $link) -and -not (Entry)) ""
  Check "and what Windows knew about its notifications" ((Noted).Count -eq 0) "$(Noted)"
  Check "its settings stay, but nothing it can make again" ((Test-Path "$settings\settings.json") -and -not (Test-Path "$settings\terminal") -and -not (Test-Path "$settings\finish")) "$((Get-ChildItem $settings -ErrorAction SilentlyContinue).Name)"

  if ($NoKeyboard) {
    $pressed = (Install) -eq 0 -and (Run $uninstaller ($silent + "/DELETESETTINGS")) -eq 0
    Start-Sleep 3
  }
  else {
    # Once more like a person, with the keyboard.
    $window = Start-Process $Setup -PassThru
    $pressed = (Press "Fleet" "{ENTER}" "installer-1-ready")
    for ($i = 0; $i -lt 120 -and -not (Entry); $i++) { Start-Sleep -Milliseconds 500 }
    Start-Sleep 2
    $pressed = $pressed -and (Press "Fleet" "{ENTER}" "installer-2-done")
    $window.WaitForExit(20000) | Out-Null
    Check "a person needs two buttons" ($pressed -and $window.HasExited -and (Entry).DisplayVersion -eq $version) "$pressed"
    Check "and the app opens" ([bool](Opened)) ""
    Start-Sleep 3
    Start-Process $uninstaller
    $pressed = (Press "Fleet Uninstall" "y" "installer-3-remove")
    Start-Sleep 3
    $pressed = $pressed -and (Press "Fleet Uninstall" "y" "installer-4-settings")
    Start-Sleep 3
    $pressed = $pressed -and (Press "Fleet Uninstall" "{ENTER}" "installer-5-removed")
    Start-Sleep 3
  }
  Check "the settings go, too, for who wants that" ($pressed -and -not (Test-Path "$local\Fleet") -and -not (Test-Path $root)) "$pressed $((Get-ChildItem "$local\Fleet" -Recurse -ErrorAction SilentlyContinue).Name) $(InFolder)"
  foreach ($file in $others) { Check "untouched: $($file.Substring($local.Length + 1))" ((Test-Path $file) -and ($made -notcontains $file -or [IO.File]::ReadAllText($file) -eq "of fleet")) "" }
}
finally {
  if ($bad) { Show-Log; Get-Content "$settings\app.log" -Tail 20 -ErrorAction SilentlyContinue }
  Get-Process FleetApp, fleet-setup, unins000 -ErrorAction SilentlyContinue | Where-Object { $_.Path -and $_.Path.StartsWith($local) } | Stop-Process -Force
  foreach ($file in $made) { Remove-Item $file -ErrorAction SilentlyContinue }
}
exit [Math]::Min($bad, 1)
