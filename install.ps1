<#
.SYNOPSIS
    Install latest tg-dlp on Windows.
.DESCRIPTION
    Fetches the latest GitHub release for tg-dlp, downloads the matching
    Windows zip archive (x64, arm64, or x86), installs tg-dlp.exe into
    LocalAppData\tg-dlp, and updates the user PATH.
#>

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {
    # Ignore if managed by OS policy
}

$Repo = "YawStar/tg-dlp"
$Binary = "tg-dlp"
$InstallDir = Join-Path $env:LOCALAPPDATA "tg-dlp"

# --- 1. Detect Windows Architecture ---
$rawArch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
$archSuffix = switch ($rawArch.ToUpperInvariant()) {
    "AMD64" { "x64" }
    "ARM64" { "arm64" }
    "X86"   { "x86" }
    default {
        throw "Unsupported Windows architecture: $rawArch"
    }
}

# --- 2. Fetch Latest Release & Matching Windows Asset ---
try {
    Write-Host "- Fetching latest release..." -ForegroundColor Cyan
    $release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest" -Headers @{ "User-Agent" = "$Binary-installer" }
} catch {
    throw "Failed to fetch latest release from GitHub: $($_.Exception.Message)"
}

if (-not $release -or -not $release.assets) {
    throw "Latest release has no downloadable assets."
}

$Archive = "${Binary}_windows_${archSuffix}.zip"
$asset = $release.assets | Where-Object { $_.name -eq $Archive } | Select-Object -First 1

if (-not $asset -or -not $asset.browser_download_url) {
    throw "Asset '$Archive' not found in latest release ($($release.tag_name))."
}

$DownloadUrl = [string]$asset.browser_download_url

# --- 3. Download, Extract, and Install ---
$tmpDir = Join-Path $env:TEMP "$Binary-install-$([Guid]::NewGuid().ToString('N'))"
New-Item -ItemType Directory -Path $tmpDir -Force | Out-Null

try {
    $tmpZip = Join-Path $tmpDir $Archive
    Write-Host "- Downloading $Archive ($($release.tag_name))..." -ForegroundColor Cyan

    try {
        Invoke-WebRequest -Uri $DownloadUrl -OutFile $tmpZip -UseBasicParsing
    } catch {
        throw "Download failed from '$DownloadUrl': $($_.Exception.Message)"
    }

    if (-not (Test-Path -LiteralPath $tmpZip) -or (Get-Item -LiteralPath $tmpZip).Length -eq 0) {
        throw "Downloaded file '$tmpZip' is empty or missing."
    }

    Write-Host "- Extracting..." -ForegroundColor Cyan
    $extractDir = Join-Path $tmpDir "extracted"
    New-Item -ItemType Directory -Path $extractDir -Force | Out-Null

    try {
        Expand-Archive -LiteralPath $tmpZip -DestinationPath $extractDir -Force
    } catch {
        throw "Failed to extract '$Archive': $($_.Exception.Message)"
    }

    $targetExeName = "$Binary.exe"
    $exe = Get-ChildItem -LiteralPath $extractDir -Recurse -File |
        Where-Object { $_.Name.Equals($targetExeName, [System.StringComparison]::OrdinalIgnoreCase) } |
        Select-Object -First 1

    if (-not $exe) {
        throw "Could not find '$targetExeName' in '$Archive'."
    }

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    $dest = Join-Path $InstallDir $targetExeName
    Copy-Item -LiteralPath $exe.FullName -Destination $dest -Force
    Write-Host "- Installed to $dest" -ForegroundColor Green

    # --- 4. Safe User PATH Update ---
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

    $existsInUserPath = $false
    foreach ($entry in $pathEntries) {
        if ($entry.TrimEnd('\').Equals($normalizedInstallDir, [System.StringComparison]::OrdinalIgnoreCase)) {
            $existsInUserPath = $true
            break
        }
    }

    if (-not $existsInUserPath) {
        Write-Host "- Adding '$normalizedInstallDir' to user PATH..." -ForegroundColor Cyan
        $newUserPath = (($pathEntries + $normalizedInstallDir) -join ';')
        [Environment]::SetEnvironmentVariable("Path", $newUserPath, "User")
    }

    $sessionEntries = @(
        ($env:Path -split ';') |
        ForEach-Object { $_.Trim() } |
        Where-Object { -not [string]::IsNullOrEmpty($_) }
    )
    $existsInSessionPath = $false
    foreach ($entry in $sessionEntries) {
        if ($entry.TrimEnd('\').Equals($normalizedInstallDir, [System.StringComparison]::OrdinalIgnoreCase)) {
            $existsInSessionPath = $true
            break
        }
    }
    if (-not $existsInSessionPath) {
        $env:Path = (($sessionEntries + $normalizedInstallDir) -join ';')
    }

    # --- 5. Verify ---
    & $dest version
} finally {
    if (Test-Path -LiteralPath $tmpDir) {
        Remove-Item -LiteralPath $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}
