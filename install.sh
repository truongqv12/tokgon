#!/bin/sh
# Universal Zero-Dependency Installer for Tokgon (Linux, CentOS 7/8/9, RHEL, Ubuntu, Debian, Alpine, macOS)
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/<owner>/tokgon/main/install.sh | sh
#   TOKGON_REPO="owner/tokgon" sh install.sh

set -eu

REPO="${TOKGON_REPO:-truongqv12/tokgon}"
VERSION="${TOKGON_VERSION:-latest}"

uname_s="$(uname -s)"
case "$uname_s" in
  Linux*)  GOOS="linux" ;;
  Darwin*) GOOS="darwin" ;;
  *)
    echo "Unsupported OS: $uname_s (use install.ps1 on Windows)" >&2
    exit 1
    ;;
esac

uname_m="$(uname -m)"
case "$uname_m" in
  x86_64|amd64)  GOARCH="amd64" ;;
  aarch64|arm64) GOARCH="arm64" ;;
  *)
    echo "Unsupported CPU architecture: $uname_m" >&2
    exit 1
    ;;
esac

ASSET="tokgon_${GOOS}_${GOARCH}.tar.gz"
if [ "$VERSION" = "latest" ]; then
  BASE_URL="https://github.com/${REPO}/releases/latest/download"
else
  BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
fi

TMP_DIR="$(mktemp -d)"
cleanup() { rm -rf "$TMP_DIR"; }
trap cleanup EXIT INT TERM

fetch_file() {
  url="$1"
  dst="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL "$url" -o "$dst"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO "$dst" "$url"
  else
    echo "Error: either curl or wget is required." >&2
    exit 1
  fi
}

echo "==> Downloading ${ASSET} from ${REPO} (${VERSION})..."
fetch_file "${BASE_URL}/${ASSET}" "${TMP_DIR}/${ASSET}"
fetch_file "${BASE_URL}/checksums.txt" "${TMP_DIR}/checksums.txt"

EXPECTED_SHA="$(awk -v a="$ASSET" '$2 == a || $2 == "*"a { print $1; exit }' "${TMP_DIR}/checksums.txt")"
if [ -z "$EXPECTED_SHA" ]; then
  echo "Error: ${ASSET} not found in checksums.txt" >&2
  exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL_SHA="$(sha256sum "${TMP_DIR}/${ASSET}" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL_SHA="$(shasum -a 256 "${TMP_DIR}/${ASSET}" | awk '{print $1}')"
else
  echo "Error: sha256sum or shasum is required to verify download integrity." >&2
  exit 1
fi

if [ "$EXPECTED_SHA" != "$ACTUAL_SHA" ]; then
  echo "Error: SHA-256 verification failed! Expected ${EXPECTED_SHA}, got ${ACTUAL_SHA}" >&2
  exit 1
fi
echo "==> SHA-256 verified: ${ACTUAL_SHA}"

tar -xzf "${TMP_DIR}/${ASSET}" -C "$TMP_DIR"

if [ "$(id -u)" -eq 0 ]; then
  INSTALL_DIR="${TOKGON_BIN_DIR:-/usr/local/bin}"
else
  INSTALL_DIR="${TOKGON_BIN_DIR:-$HOME/.local/bin}"
fi

mkdir -p "$INSTALL_DIR"
mv -f "${TMP_DIR}/tokgon" "${INSTALL_DIR}/tokgon"
chmod 0755 "${INSTALL_DIR}/tokgon"

echo "==> Installed static binary to ${INSTALL_DIR}/tokgon"
"${INSTALL_DIR}/tokgon" setup --repo "$REPO"
