#!/usr/bin/env bash
#
# Uninstall tg-dlp on Linux, macOS, or Android (Termux).
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/YawStar/tg-dlp/main/uninstall.sh | bash
#
# Environment overrides:
#   TGDLP_INSTALL_DIR  install directory (default: /usr/local/bin or $PREFIX/bin on Termux)

set -euo pipefail

BINARY="tg-dlp"

# ---- Detect Termux & Install Directory ----
IS_TERMUX=false
if [[ -n "${PREFIX:-}" && "$PREFIX" == *"com.termux"* ]]; then
    IS_TERMUX=true
fi

if [[ -n "${TGDLP_INSTALL_DIR:-}" ]]; then
    INSTALL_DIR="$TGDLP_INSTALL_DIR"
elif [[ "$IS_TERMUX" == true ]]; then
    INSTALL_DIR="${PREFIX}/bin"
else
    INSTALL_DIR="/usr/local/bin"
fi

TARGET="${INSTALL_DIR}/${BINARY}"

echo "- Uninstalling ${BINARY}..."

# ---- Remove Binary ----
if [[ -e "$TARGET" || -L "$TARGET" ]]; then
    if [[ -w "$INSTALL_DIR" ]] || [[ "$IS_TERMUX" == true ]]; then
        rm -f "$TARGET"
    else
        echo "- Requesting sudo to remove $TARGET..."
        sudo rm -f "$TARGET"
    fi
    echo "  Removed $TARGET"
else
    echo "  $TARGET was not found."
fi

# ---- Check Remaining Copies in PATH ----
if command -v "$BINARY" >/dev/null 2>&1; then
    OTHER_BIN="$(command -v "$BINARY")"
    echo "  Note: Another '$BINARY' binary is still in PATH at: $OTHER_BIN"
else
    echo "  '$BINARY' is no longer found in PATH."
fi

echo "- Uninstall complete."
