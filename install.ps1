<#
.SYNOPSIS
    Install tg-dlp on Windows.
.DESCRIPTION
    Downloads a GitHub release archive for the detected Windows architecture,
    installs tg-dlp.exe into LocalAppData\tg-dlp, and updates the user PATH safely.
#>

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

$Repo = "YawStar/tg-dlp"
$Binary = "tg-dlp"

# Optional overrides via environment variables when piped into iex:
# $env:TG_DLP_VERSION, $env:TG_DLP_INSTALL_DIR, $env:TG_DLP_ASSET_NAME
$Version = if (-not [string]::IsNullOrWhiteSpace($env:TG_DLP_VERSION)) { $env:TG_DLP_VERSION.Trim() } else { "latest" }
$InstallDir = if (-not [string]::IsNullOrWhiteSpace($env:TG_DLP_INSTALL_DIR)) { $env:TG_DLP_INSTALL_DIR.Trim() } else { Join-Path $env:LOCALAPPDATA "tg-dlp" }
$AssetName = if (-not [string]::IsNullOrWhiteSpace($env:TG_DLP_ASSET_NAME)) { $env:TG_DLP_ASSET_NAME.Trim() } else { "" }

# --- 1. Detect Architecture (handle 32-bit host process on 64-bit OS) ---
$rawArch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
$arch = switch ($rawArch.ToUpperInvariant()) {
    "AMD64" { "amd64" }
    "ARM64" { "arm64" }
    default {
        throw "Unsupported Windows architecture: $rawArch"
    }
}

# --- 2. Resolve Release Version & Download URL ---
try {
    if ($Version -eq "latest") {
        Write-Host "- Fetching latest release metadata from GitHub..." -ForegroundColor Cyan
        $release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest" -Headers @{ "User-Agent" = "$Binary-installer" }
        if (-not $release -or -not $release.tag_name) {
            throw "GitHub API did not return a valid release tag."
        }
        $Version = [string]$release.tag_name
    }
} catch {
    throw "Failed to resolve release version '$Version' for $Repo : $($_.Exception.Message)"
}

$Archive = if ([string]::IsNullOrWhiteSpace($AssetName)) {
    "${Binary}_windows_${arch}.zip"
} else {
    $AssetName
}
$DownloadUrl = "https://github.com/$Repo/releases/download/$Version/$Archive"

# --- 3. Download, Extract, and Install ---
$tmpDir = Join-Path $env:TEMP "$Binary-install-$([Guid]::NewGuid().ToString('N'))"
New-Item -ItemType Directory -Path $tmpDir -Force | Out-Null

try {
    $tmpZip = Join-Path $tmpDir $Archive
    Write-Host "- Downloading $Archive ($Version)..." -ForegroundColor Cyan

    try {
        Invoke-WebRequest -Uri $DownloadUrl -OutFile $tmpZip -UseBasicParsing
    } catch {
        throw "Download failed from '$DownloadUrl'. Check that tag '$Version' and asset '$Archive' exist. Details: $($_.Exception.Message)"
    }

    if (-not (Test-Path -LiteralPath $tmpZip) -or (Get-Item -LiteralPath $tmpZip).Length -eq 0) {
        throw "Downloaded archive '$tmpZip' is missing or empty."
    }

    Write-Host "- Extracting archive..." -ForegroundColor Cyan
    $extractDir = Join-Path $tmpDir "extracted"
    New-Item -ItemType Directory -Path $extractDir -Force | Out-Null

    try {
        Expand-Archive -LiteralPath $tmpZip -DestinationPath $extractDir -Force
    } catch {
        throw "Failed to extract '$Archive': $($_.Exception.Message)"
    }

    $exe = Get-ChildItem -Path $extractDir -Filter "$Binary.exe" -Recurse -File | Select-Object -First 1
    if (-not $exe) {
        throw "Could not find '$Binary.exe' inside extracted archive '$Archive'."
    }

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    $dest = Join-Path $InstallDir "$Binary.exe"
    Copy-Item -LiteralPath $exe.FullName -Destination $dest -Force

    if (-not (Test-Path -LiteralPath $dest)) {
        throw "Failed to copy binary to '$dest'."
    }
    Write-Host "- Installed to $dest" -ForegroundColor Green

    # --- 4. Safe User PATH Update (no leading/trailing ';' and no duplicates) ---
    $normalizedInstallDir = $InstallDir.TrimEnd('\')
    $rawUserPath = [Environment]::GetEnvironmentVariable("Path", "User")
    $pathEntries = @()

    if (-not [string]::IsNullOrWhiteSpace($rawUserPath)) {
        $pathEntries = @(
            $rawUserPath.Split(';') |
            ForEach-Object { $_.Trim() } |
            Where-Object { -not [string]::IsNullOrEmpty($_) }
        )
    }

    $alreadyInUserPath = $false
    foreach ($entry in $pathEntries) {
        if ($entry.TrimEnd('\').Equals($normalizedInstallDir, [System.StringComparison]::OrdinalIgnoreCase)) {
            $alreadyInUserPath = $true
            break
        }
    }

    if (-not $alreadyInUserPath) {
        Write-Host "- Adding '$normalizedInstallDir' to User PATH..." -ForegroundColor Cyan
        $updatedEntries = $pathEntries + $normalizedInstallDir
        $newUserPath = $updatedEntries -join ';'
        [Environment]::SetEnvironmentVariable("Path", $newUserPath, "User")
        Write-Host "  Updated persistent User PATH." -ForegroundColor Green
    } else {
        Write-Host "- '$normalizedInstallDir' is already in User PATH." -ForegroundColor DarkGray
    }

    $sessionEntries = @(
        ($env:Path -split ';') |
        ForEach-Object { $_.Trim() } |
        Where-Object { -not [string]::IsNullOrEmpty($_) }
    )
    $inSessionPath = $false
    foreach ($entry in $sessionEntries) {
        if ($entry.TrimEnd('\').Equals($normalizedInstallDir, [System.StringComparison]::OrdinalIgnoreCase)) {
            $inSessionPath = $true
            break
        }
    }
    if (-not $inSessionPath) {
        $env:Path = (($sessionEntries + $normalizedInstallDir) -join ';')
    }

    # --- 5. Verify Binary ---
    Write-Host "- Verifying installation..." -ForegroundColor Cyan
    & $dest version
} finally {
    if (Test-Path -LiteralPath $tmpDir) {
        Remove-Item -LiteralPath $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}