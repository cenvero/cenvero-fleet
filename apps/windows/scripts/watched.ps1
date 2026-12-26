# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
# watched.ps1 -Seconds N -Program FILE: runs a program with a window, prints what
# it says, ends it when it takes too long, and exits with its status.
param([Parameter(Mandatory)][int]$Seconds, [Parameter(Mandatory)][string]$Program)
$ErrorActionPreference = "Stop"
$log = New-TemporaryFile
$errors = New-TemporaryFile
$process = Start-Process $Program -PassThru -RedirectStandardOutput $log -RedirectStandardError $errors
$null = $process.Handle # without this the exit code is lost
$ended = $process.WaitForExit($Seconds * 1000)
if (-not $ended) { $process.Kill($true); $process.WaitForExit() }
Get-Content $log, $errors
if (-not $ended) { Write-Host "BAD  took longer than $Seconds seconds"; exit 124 }
if ($process.ExitCode -ne 0) {
  Write-Host ("BAD  ended with status 0x{0:X}" -f $process.ExitCode)
  # What the system knows about a crash the program could not write down itself.
  Get-WinEvent -FilterHashtable @{ LogName = "Application"; StartTime = $process.StartTime; ProviderName = "Application Error", ".NET Runtime" } -ErrorAction SilentlyContinue | Select-Object -First 4 | ForEach-Object { Write-Host $_.Message }
}
exit $process.ExitCode
