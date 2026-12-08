#!/usr/bin/env bash
# Switchyard installer for Linux, Steam Deck (SteamOS), and macOS.
# Downloads the latest release from GitHub and creates App Menu + Desktop shortcuts.
set -euo pipefail

REPO="${SWITCHYARD_REPO:-jamesplotts/switchyard}"
OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"

case "$OS" in
  linux)  GOOS="linux" ;;
  darwin) GOOS="darwin" ;;
  *)
    echo "Unsupported OS: $OS (on Windows, use install.ps1 or download the .exe from GitHub Releases)" >&2
    exit 1
    ;;
esac

case "$ARCH" in
  x86_64|amd64)  GOARCH="amd64" ;;
  aarch64|arm64) GOARCH="arm64" ;;
  *)
    echo "Unsupported CPU architecture: $ARCH" >&2
    exit 1
    ;;
esac

echo "Fetching latest Switchyard release from github.com/${REPO}..."
RELEASE_JSON="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest")"
TAG="$(printf '%s' "$RELEASE_JSON" | grep -m1 '"tag_name"' | sed -E 's/.*"tag_name":[[:space:]]*"([^"]+)".*/\1/')"
VER="${TAG#v}"
ASSET_NAME="switchyard-${VER}-${GOOS}-${GOARCH}.tar.gz"
DOWNLOAD_URL="https://github.com/${REPO}/releases/download/${TAG}/${ASSET_NAME}"

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

echo "Downloading ${ASSET_NAME}..."
curl -fsSL "$DOWNLOAD_URL" -o "${TMP_DIR}/${ASSET_NAME}"
tar -xzf "${TMP_DIR}/${ASSET_NAME}" -C "$TMP_DIR"

BIN_PATH="${TMP_DIR}/switchyard-${VER}-${GOOS}-${GOARCH}"
chmod +x "$BIN_PATH"

echo "Installing Switchyard binary, icon, and shortcuts..."
"$BIN_PATH" --install-app "$@"

echo ""
echo "Switchyard ${TAG} is installed! Launch it from your Application Menu, Desktop icon, or by running:"
echo "  ~/.local/bin/switchyard"
