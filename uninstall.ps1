<#
.SYNOPSIS
    Uninstall tg-dlp on Windows.
.DESCRIPTION
    Removes tg-dlp.exe and the installation directory from LocalAppData\tg-dlp,
    and cleans up the entry from the user PATH and current session PATH.
#>

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

$Binary = "tg-dlp"
$InstallDir = Join-Path $env:LOCALAPPDATA "tg-dlp"
$exePath = Join-Path $InstallDir "$Binary.exe"

Write-Host "- Uninstalling $Binary..." -ForegroundColor Cyan

# --- 1. Remove Binary & Install Directory ---
$removedAny = $false

if (Test-Path -LiteralPath $exePath) {
    try {
        Remove-Item -LiteralPath $exePath -Force
        Write-Host "  Removed $exePath" -ForegroundColor Green
        $removedAny = $true
    } catch {
        throw "Failed to remove '$exePath'. Close any running $Binary.exe process and try again. Details: $($_.Exception.Message)"
    }
}

if (Test-Path -LiteralPath $InstallDir) {
    $remaining = @(Get-ChildItem -LiteralPath $InstallDir -Force -ErrorAction SilentlyContinue)
    if ($remaining.Count -eq 0) {
        Remove-Item -LiteralPath $InstallDir -Force -ErrorAction SilentlyContinue
        Write-Host "  Removed empty directory $InstallDir" -ForegroundColor Green
    } else {
        Write-Host "  Left directory $InstallDir intact because additional files exist:" -ForegroundColor Yellow
        foreach ($item in $remaining) {
            Write-Host "    - $($item.Name)" -ForegroundColor DarkGray
        }
    }
}

if (-not $removedAny) {
    Write-Host "  $Binary.exe was not found in $InstallDir." -ForegroundColor DarkGray
}

# --- 2. Remove from Persistent User PATH ---
$normalizedInstallDir = $InstallDir.TrimEnd('\')
$rawUserPath = [Environment]::GetEnvironmentVariable("Path", "User")

if (-not [string]::IsNullOrWhiteSpace($rawUserPath)) {
    $userEntries = @(
        $rawUserPath.Split(';') |
        ForEach-Object { $_.Trim() } |
        Where-Object { -not [string]::IsNullOrEmpty($_) }
    )

    $filteredUserEntries = @(
        foreach ($entry in $userEntries) {
            if (-not $entry.TrimEnd('\').Equals($normalizedInstallDir, [System.StringComparison]::OrdinalIgnoreCase)) {
                $entry
            }
        }
    )

    if ($filteredUserEntries.Count -ne $userEntries.Count) {
        $newUserPath = $filteredUserEntries -join ';'
        [Environment]::SetEnvironmentVariable("Path", $newUserPath, "User")
        Write-Host "  Removed '$normalizedInstallDir' from persistent User PATH." -ForegroundColor Green
    } else {
        Write-Host "  '$normalizedInstallDir' was not in persistent User PATH." -ForegroundColor DarkGray
    }
}

# --- 3. Remove from Current PowerShell Session PATH ---
if (-not [string]::IsNullOrWhiteSpace($env:Path)) {
    $sessionEntries = @(
        ($env:Path -split ';') |
        ForEach-Object { $_.Trim() } |
        Where-Object { -not [string]::IsNullOrEmpty($_) }
    )

    $filteredSessionEntries = @(
        foreach ($entry in $sessionEntries) {
            if (-not $entry.TrimEnd('\').Equals($normalizedInstallDir, [System.StringComparison]::OrdinalIgnoreCase)) {
                $entry
            }
        }
    )

    if ($filteredSessionEntries.Count -ne $sessionEntries.Count) {
        $env:Path = ($filteredSessionEntries -join ';')
        Write-Host "  Removed '$normalizedInstallDir' from current session PATH." -ForegroundColor Green
    }
}

Write-Host "- Uninstall complete." -ForegroundColor Green
