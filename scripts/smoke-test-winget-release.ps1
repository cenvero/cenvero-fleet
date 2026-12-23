# SPDX-License-Identifier: AGPL-3.0-or-later

[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [string]$ManifestDirectory,

    [Parameter(Mandatory = $true)]
    [string]$ExpectedVersion
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$winget = Get-Command winget -ErrorAction Stop
$manifestPath = (Resolve-Path -LiteralPath $ManifestDirectory -ErrorAction Stop).Path

& $winget.Source validate $manifestPath
$validationExitCode = $LASTEXITCODE
# WINGET_CONFIG_ERROR_MANIFEST_VALIDATION_WARNING means validation completed
# with warnings only. All other nonzero results remain fatal.
$validationWarningExitCode = -1978335192 # 0x8A150028 as signed int32
if ($validationExitCode -ne 0 -and $validationExitCode -ne $validationWarningExitCode) {
    throw "winget validate failed: $validationExitCode"
}

# The test ends by uninstalling the package, so it must not start on a machine
# that already has it: that copy would be removed as well.
foreach ($query in @(@('--id', 'Cenvero.Fleet'), @('--name', 'Cenvero Fleet'))) {
    & $winget.Source list @query --exact --accept-source-agreements --disable-interactivity | Out-Null
    if ($LASTEXITCODE -eq 0) {
        throw 'Cenvero Fleet is already installed through WinGet on this machine; run this test on a clean one'
    }
}

# LocalManifestFiles is a machine-wide setting and off by default. Remember how
# it was, to put it back at the end; $null means that could not be read.
$localManifestsWereEnabled = $null
try {
    $exported = (& $winget.Source settings export) -join "`n" | ConvertFrom-Json
    $localManifestsWereEnabled = [bool]$exported.adminSettings.LocalManifestFiles
}
catch {
    Write-Warning "could not read the WinGet settings: $($_.Exception.Message)"
}
& $winget.Source settings --enable LocalManifestFiles
if ($LASTEXITCODE -ne 0) {
    throw "could not enable local manifest files: $LASTEXITCODE"
}

$installAttempted = $false
$installed = $false
$operationFailure = $null
$cleanupFailure = $null
try {
    $installAttempted = $true
    & $winget.Source install --manifest $manifestPath --silent --accept-package-agreements --accept-source-agreements --disable-interactivity
    if ($LASTEXITCODE -ne 0) {
        throw "local WinGet install failed: $LASTEXITCODE"
    }
    $installed = $true

    $fleet = Join-Path $env:LOCALAPPDATA 'Microsoft\WinGet\Links\fleet.exe'
    if (-not (Test-Path -LiteralPath $fleet)) {
        $packages = Join-Path $env:LOCALAPPDATA 'Microsoft\WinGet\Packages'
        $fleet = Get-ChildItem -LiteralPath $packages -Filter fleet.exe -Recurse -ErrorAction SilentlyContinue |
            Select-Object -First 1 -ExpandProperty FullName
    }
    if (-not $fleet) {
        throw 'WinGet install did not create or install fleet.exe'
    }

    $reported = ((& $fleet --version) -join "`n").Trim()
    $expected = "Cenvero Fleet $ExpectedVersion"
    if ($LASTEXITCODE -ne 0 -or $reported -cne $expected) {
        throw "installed Fleet version mismatch: expected '$expected', got '$reported'"
    }
}
catch {
    $operationFailure = $_
}
finally {
    if ($installAttempted) {
        try {
            & $winget.Source uninstall --id Cenvero.Fleet --exact --silent --accept-source-agreements --disable-interactivity
            $uninstallExitCode = $LASTEXITCODE
            $packageNotFoundExitCode = -1978335212 # 0x8A150014 as signed int32
            if ($uninstallExitCode -eq $packageNotFoundExitCode) {
                # A local-manifest portable install is not catalog-correlated by
                # identifier yet, so remove that exact display name via WinGet.
                & $winget.Source uninstall --name 'Cenvero Fleet' --exact --silent --accept-source-agreements --disable-interactivity
                $uninstallExitCode = $LASTEXITCODE
            }
            # After a failed install there may be nothing to remove.
            $nothingToRemove = -not $installed -and $uninstallExitCode -eq $packageNotFoundExitCode
            if ($uninstallExitCode -ne 0 -and -not $nothingToRemove) {
                $cleanupFailure = "local WinGet uninstall failed: $uninstallExitCode"
            }
        }
        catch {
            $cleanupFailure = "local WinGet uninstall failed: $($_.Exception.Message)"
        }
    }
    if ($localManifestsWereEnabled -eq $false) {
        & $winget.Source settings --disable LocalManifestFiles
        if ($LASTEXITCODE -ne 0) {
            Write-Warning "could not turn local manifest files off again: $LASTEXITCODE; run: winget settings --disable LocalManifestFiles"
        }
    }
    elseif ($null -eq $localManifestsWereEnabled) {
        Write-Warning 'local manifest files are left on; to turn them off run: winget settings --disable LocalManifestFiles'
    }
}

if ($operationFailure) {
    if ($cleanupFailure) {
        throw "$($operationFailure.Exception.Message) Cleanup also failed: $cleanupFailure"
    }
    throw $operationFailure
}
if ($cleanupFailure) {
    throw $cleanupFailure
}
