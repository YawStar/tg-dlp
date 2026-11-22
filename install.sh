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
OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"

# Termux ဟုတ်/မဟုတ် စစ်ဆေးခြင်း
IS_TERMUX=false
if [[ -n "${PREFIX:-}" && "$PREFIX" == *"com.termux"* ]]; then
    IS_TERMUX=true
    OS="android"
fi

# OS နှင့် Arch ကို သတ်မှတ်ခြင်း
case "$OS" in
    linux|darwin|android) ;;
    *)
        echo "Error: Unsupported OS: $OS" >&2
        exit 1
        ;;
esac

case "$ARCH" in
    x86_64|amd64) ARCH="amd64" ;;
    arm64|aarch64) ARCH="arm64" ;;
    *)
        echo "Error: Unsupported architecture: $ARCH" >&2
        exit 1
        ;;
esac

# ---- Install Directory သတ်မှတ်ခြင်း ----
if [[ -n "${TGDLP_INSTALL_DIR:-}" ]]; then
    INSTALL_DIR="$TGDLP_INSTALL_DIR"
elif [[ "$IS_TERMUX" == true ]]; then
    INSTALL_DIR="$PREFIX/bin"  # Termux အတွက်
else
    INSTALL_DIR="/usr/local/bin" # Linux/macOS အတွက်
fi

# ---- Resolve latest version ----
if [[ "$VERSION" == "latest" ]]; then
    echo "- Fetching latest release..."
    VERSION="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" \
        | grep -E '"tag_name":' \
        | sed -E 's/.*"tag_name": *"([^"]+)".*/\1/')"
    if [[ -z "$VERSION" ]]; then
        echo "Error: Could not determine latest version." >&2
        exit 1
    fi
fi

# ---- Download URL ဖန်တီးခြင်း ----
# Termux အတွက် Android binary ရှိမရှိ စစ်ဆေးပါ
# Android ဆိုပေမယ့် Termux မှာမို့ linux binary သုံးလို့ရ
if [[ "$OS" == "android" ]]; then
    ARCHIVE="${BINARY}_linux_${ARCH}.tar.gz"
else
    ARCHIVE="${BINARY}_${OS}_${ARCH}.tar.gz"
fi

URL="https://github.com/${REPO}/releases/download/${VERSION}/${ARCHIVE}"

echo "- Downloading ${ARCHIVE}..."
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

if ! curl -fsSL "$URL" -o "${TMP_DIR}/${ARCHIVE}"; then
    echo "Error: Failed to download from $URL" >&2
    echo "Please check if the release exists and the filename is correct." >&2
    exit 1
fi

echo "- Extracting..."
tar -xzf "${TMP_DIR}/${ARCHIVE}" -C "$TMP_DIR"

BIN_PATH="$(find "$TMP_DIR" -type f -name "$BINARY" | head -n1)"
if [[ -z "$BIN_PATH" ]]; then
    echo "Error: Could not find $BINARY in the archive." >&2
    exit 1
fi

# ---- Install ----
if [[ ! -d "$INSTALL_DIR" ]]; then
    echo "- Creating $INSTALL_DIR..."
    mkdir -p "$INSTALL_DIR" 2>/dev/null || sudo mkdir -p "$INSTALL_DIR"
fi

# Termux မဟုတ်ရင် sudo လိုအပ်နိုင်တယ်
if [[ -w "$INSTALL_DIR" ]]; then
    install -m 0755 "$BIN_PATH" "${INSTALL_DIR}/${BINARY}"
else
    echo "- Requesting sudo to install to $INSTALL_DIR..."
    sudo install -m 0755 "$BIN_PATH" "${INSTALL_DIR}/${BINARY}"
fi

echo "- Installed to ${INSTALL_DIR}/${BINARY}"

# ---- Verify ----
if command -v "$BINARY" >/dev/null 2>&1; then
    "$BINARY" version
else
    echo "- WARNING: $INSTALL_DIR is not in your PATH." >&2
    echo "  Add it with: export PATH=\"$INSTALL_DIR:\$PATH\"" >&2
fi
