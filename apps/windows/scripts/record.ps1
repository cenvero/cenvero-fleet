# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
# record.ps1 -App FOLDER -Version V: for tests; notes about the folder FOLDER.next what
# internal/appswap notes about an update that it has checked, and returns the file.
param([Parameter(Mandatory)][string]$App, [Parameter(Mandatory)][string]$Version)
$ErrorActionPreference = "Stop"
$next = "$App.next"
$lines = [Collections.Generic.List[string]]::new()
foreach ($path in [IO.Directory]::GetFileSystemEntries($next, "*", "AllDirectories")) {
  $name = $path.Substring($next.Length + 1).Replace("\", "/").ToLowerInvariant()
  if ([IO.Directory]::Exists($path)) { $lines.Add("$name/`n") }
  else { $lines.Add("$name`t$([IO.FileInfo]::new($path).Length)`t$((Get-FileHash -LiteralPath $path).Hash.ToLowerInvariant())`n") }
}
$lines.Sort([StringComparer]::Ordinal)
$digest = [Convert]::ToHexString([Security.Cryptography.SHA256]::HashData([Text.Encoding]::UTF8.GetBytes(-join $lines))).ToLowerInvariant()
$record = Join-Path ([Environment]::GetFolderPath("LocalApplicationData")) "Fleet\App\updates\prepared.json"
New-Item -ItemType Directory -Force (Split-Path $record) | Out-Null
[IO.File]::WriteAllText($record, (@{ app = $App; version = $Version; digest = $digest } | ConvertTo-Json))
$record
