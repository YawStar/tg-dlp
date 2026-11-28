#!/usr/bin/env bash
#
# Install tg-dlp on Linux, macOS, or Android (Termux).
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/YawStar/tg-dlp/main/install.sh | bash
#
# Environment overrides:
#   TGDLP_VERSION      release version (default: latest)
#   TGDLP_INSTALL_DIR  install directory (default: /usr/local/bin or $PREFIX/bin on Termux)
#   TGDLP_REPO         GitHub repo (default: YawStar/tg-dlp)

set -euo pipefail

REPO="${TGDLP_REPO:-YawStar/tg-dlp}"
BINARY="tg-dlp"
VERSION="${TGDLP_VERSION:-latest}"

# ---- Detect OS / Arch / Termux ----
UNAME_S="$(uname -s | tr '[:upper:]' '[:lower:]')"
RAW_ARCH="$(uname -m)"

IS_TERMUX=false
if [[ -n "${PREFIX:-}" && "$PREFIX" == *"com.termux"* ]]; then
    IS_TERMUX=true
fi

# Termux uses Linux release binaries (never an "android" asset name).
if [[ "$IS_TERMUX" == true ]]; then
    OS_ASSET="linux"
    OS_LABEL="termux-linux"
else
    case "$UNAME_S" in
        linux)
            OS_ASSET="linux"
            OS_LABEL="linux"
            ;;
        darwin)
            OS_ASSET="macOS"
            OS_LABEL="macOS"
            ;;
        *)
            echo "Error: Unsupported OS: $UNAME_S" >&2
            exit 1
            ;;
    esac
fi

case "$RAW_ARCH" in
    x86_64|amd64) ARCH="amd64" ;;
    arm64|aarch64) ARCH="arm64" ;;
    armv7l|armv7) ARCH="armv7" ;;
    armv6l|armv6) ARCH="armv6" ;;
    armv5l|armv5) ARCH="armv5" ;;
    i386|i686) ARCH="i386" ;;
    *)
        echo "Error: Unsupported architecture: $RAW_ARCH" >&2
        exit 1
        ;;
esac

# ---- Install Directory ----
if [[ -n "${TGDLP_INSTALL_DIR:-}" ]]; then
    INSTALL_DIR="$TGDLP_INSTALL_DIR"
elif [[ "$IS_TERMUX" == true ]]; then
    INSTALL_DIR="${PREFIX}/bin"
else
    INSTALL_DIR="/usr/local/bin"
fi

# ---- Fetch Release Metadata ----
if [[ "$VERSION" == "latest" ]]; then
    echo "- Fetching latest release..."
    RELEASE_JSON="$(curl -fsSL -H "User-Agent: ${BINARY}-installer" "https://api.github.com/repos/${REPO}/releases/latest")"
    VERSION="$(printf '%s\n' "$RELEASE_JSON" | grep -E '"tag_name":' | head -n1 | sed -E 's/.*"tag_name": *"([^"]+)".*/\1/')"
    if [[ -z "$VERSION" ]]; then
        echo "Error: Could not determine latest version." >&2
        exit 1
    fi
else
    RELEASE_JSON="$(curl -fsSL -H "User-Agent: ${BINARY}-installer" "https://api.github.com/repos/${REPO}/releases/tags/${VERSION}")"
fi

ARCHIVE="${BINARY}_${OS_ASSET}_${ARCH}.tar.gz"
URL="$(printf '%s\n' "$RELEASE_JSON" | grep -E '"browser_download_url":' | grep -F "/${ARCHIVE}\"" | head -n1 | sed -E 's/.*"browser_download_url": *"([^"]+)".*/\1/')"

if [[ -z "$URL" ]]; then
    URL="https://github.com/${REPO}/releases/download/${VERSION}/${ARCHIVE}"
fi

echo "- Downloading ${ARCHIVE} (${VERSION})..."
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

if ! curl -fsSL -H "User-Agent: ${BINARY}-installer" "$URL" -o "${TMP_DIR}/${ARCHIVE}"; then
    echo "Error: Failed to download from $URL" >&2
    echo "Please check if release '${VERSION}' and asset '${ARCHIVE}' exist." >&2
    exit 1
fi

if [[ ! -s "${TMP_DIR}/${ARCHIVE}" ]]; then
    echo "Error: Downloaded archive '${ARCHIVE}' is empty." >&2
    exit 1
fi

echo "- Extracting..."
if gzip -t "${TMP_DIR}/${ARCHIVE}" 2>/dev/null; then
    tar -xzf "${TMP_DIR}/${ARCHIVE}" -C "$TMP_DIR"
elif tar -tf "${TMP_DIR}/${ARCHIVE}" >/dev/null 2>&1; then
    echo "- Notice: '${ARCHIVE}' is an uncompressed tar archive; extracting with tar -xf..."
    tar -xf "${TMP_DIR}/${ARCHIVE}" -C "$TMP_DIR"
else
    echo "Error: Downloaded file '${ARCHIVE}' is neither a valid gzip archive nor a valid tar archive." >&2
    head -c 200 "${TMP_DIR}/${ARCHIVE}" >&2 || true
    echo "" >&2
    exit 1
fi

BIN_PATH="$(find "$TMP_DIR" -maxdepth 3 -type f -name "$BINARY" | head -n1)"
if [[ -z "$BIN_PATH" ]]; then
    echo "Error: Could not find $BINARY in the archive." >&2
    exit 1
fi

# ---- Install ----
if [[ ! -d "$INSTALL_DIR" ]]; then
    echo "- Creating $INSTALL_DIR..."
    if [[ -w "$(dirname "$INSTALL_DIR")" ]] || [[ "$IS_TERMUX" == true ]]; then
        mkdir -p "$INSTALL_DIR"
    else
        sudo mkdir -p "$INSTALL_DIR"
    fi
fi

if [[ -w "$INSTALL_DIR" ]] || [[ "$IS_TERMUX" == true ]]; then
    install -m 0755 "$BIN_PATH" "${INSTALL_DIR}/${BINARY}"
else
    echo "- Requesting sudo to install to $INSTALL_DIR..."
    sudo install -m 0755 "$BIN_PATH" "${INSTALL_DIR}/${BINARY}"
fi

echo "- Installed to ${INSTALL_DIR}/${BINARY} (${OS_LABEL})"

# ---- Verify ----
if command -v "$BINARY" >/dev/null 2>&1; then
    "$BINARY" version
else
    echo "- WARNING: $INSTALL_DIR is not in your PATH." >&2
    echo "  Add it with: export PATH=\"$INSTALL_DIR:\$PATH\"" >&2
fi
