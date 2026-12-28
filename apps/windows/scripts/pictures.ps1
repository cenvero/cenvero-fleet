# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
# pictures.ps1 -App FleetApp.exe -Output FOLDER -Part NAME: pictures of every
# screen, in parts that can be made side by side: scenes-1 to scenes-4, use (what
# happens while somebody uses it), sizes (every size of the window), and a few
# scenes at a scale of 150% (large-letters) and in high contrast (contrast). It
# changes the settings of the display, so it is for build machines.
param([Parameter(Mandatory)][string]$App, [Parameter(Mandatory)][string]$Output, [Parameter(Mandatory)][ValidateSet("scenes-1", "scenes-2", "scenes-3", "scenes-4", "use", "sizes", "large-letters", "contrast")][string]$Part)
$ErrorActionPreference = "Stop"
New-Item -ItemType Directory -Force $Output | Out-Null
$env:FLEET_SNAPSHOTS = $Output
Add-Type -Namespace Fleet -Name Display -MemberDefinition @'
[StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)] public struct Contrast { public int Size; public int Flags; public string Scheme; }
[DllImport("user32.dll", EntryPoint = "SystemParametersInfoW", SetLastError = true)] public static extern bool Set(uint action, int value, IntPtr data, uint how);
[DllImport("user32.dll", EntryPoint = "SystemParametersInfoW", SetLastError = true, CharSet = CharSet.Unicode)] public static extern bool Set(uint action, int value, ref Contrast data, uint how);
'@
try { Set-DisplayResolution -Width 1920 -Height 1080 -Force | Out-Null } catch { Write-Host "the display keeps its size: $_" }

$contrast = [Fleet.Display+Contrast]@{ Size = 16; Flags = 0x3F; Scheme = "High Contrast Black" }
if ($Part -eq "large-letters") {
  $env:FLEET_SNAPSHOTS_AGAIN = "-150"
  [Fleet.Display]::Set(0x9F, 2, [IntPtr]::Zero, 1) | Out-Null # two steps above the recommended scale
  Start-Sleep 1
}
elseif ($Part -eq "contrast") {
  $env:FLEET_SNAPSHOTS_AGAIN = "-contrast"
  [Fleet.Display]::Set(0x43, 16, [ref]$contrast, 3) | Out-Null
  Start-Sleep 3
}
else { $env:FLEET_SNAPSHOTS_PART = $Part }
& "$PSScriptRoot\watched.ps1" -Seconds 600 -Program $App
$status = $LASTEXITCODE
if ($Part -eq "large-letters") { [Fleet.Display]::Set(0x9F, 0, [IntPtr]::Zero, 1) | Out-Null }
if ($Part -eq "contrast") { $contrast.Flags = 0x3E; [Fleet.Display]::Set(0x43, 16, [ref]$contrast, 3) | Out-Null }
exit [Math]::Min([Math]::Abs($status), 1)
