#!/bin/sh
# TetherX portable 1-line installer for Linux & macOS
# Usage:
#   curl -fsSL https://tommytbomar-dot.github.io/tetherx/install.sh | sh
# Optional environment variables:
#   TETHERX_VERSION=v1.5.0      Pin a specific release tag (leading 'v' optional)
#   TETHERX_INSTALL_DIR=PATH    Override target directory (default: /usr/local/bin)
set -eu

REPO="tommytbomar-dot/tetherx"
RELEASES_URL="https://github.com/${REPO}/releases"
API_LATEST="https://api.github.com/repos/${REPO}/releases/latest"

log() {
  printf '%s\n' "==> $*"
}

err() {
  printf '%s\n' "ERROR: $*" >&2
}

need_cmd() {
  command -v "$1" >/dev/null 2>&1
}

fetch_to_stdout() {
  if need_cmd curl; then
    curl -fsSL -H "Accept: application/vnd.github+json" "$1"
  elif need_cmd wget; then
    wget -qO- "$1"
  else
    err "Neither curl nor wget is installed."
    exit 1
  fi
}

download_file() {
  _url="$1"
  _dest="$2"
  if need_cmd curl; then
    curl -fsSL -o "$_dest" "$_url"
  elif need_cmd wget; then
    wget -qO "$_dest" "$_url"
  else
    err "Neither curl nor wget is installed."
    exit 1
  fi
}

sha256_file() {
  _file="$1"
  if need_cmd sha256sum; then
    sha256sum "$_file" | awk '{print $1}'
  elif need_cmd shasum; then
    shasum -a 256 "$_file" | awk '{print $1}'
  elif need_cmd openssl; then
    openssl dgst -sha256 "$_file" | awk '{print $NF}'
  else
    err "No SHA-256 tool found (need sha256sum, shasum, or openssl)."
    exit 1
  fi
}

detect_os() {
  _raw="$(uname -s)"
  case "$_raw" in
    Linux*)  printf 'linux' ;;
    Darwin*) printf 'darwin' ;;
    *)
      err "Unsupported OS: ${_raw}. Visit ${RELEASES_URL}/latest for downloads."
      exit 1
      ;;
  esac
}

detect_arch() {
  _raw="$(uname -m)"
  case "$_raw" in
    x86_64|amd64)   printf 'amd64' ;;
    aarch64|arm64)  printf 'arm64' ;;
    *)
      err "Unsupported CPU architecture: ${_raw}. Visit ${RELEASES_URL}/latest for downloads."
      exit 1
      ;;
  esac
}

resolve_latest_tag() {
  if [ -n "${TETHERX_VERSION:-}" ]; then
    printf '%s' "$TETHERX_VERSION"
    return 0
  fi

  _json=""
  if _json="$(fetch_to_stdout "$API_LATEST" 2>/dev/null)"; then
    _tag="$(printf '%s' "$_json" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
    if [ -n "$_tag" ]; then
      printf '%s' "$_tag"
      return 0
    fi
  fi

  err "Could not resolve the latest TetherX release tag from GitHub."
  err "No release may be published yet, or GitHub API may be rate-limited."
  err "Check: ${RELEASES_URL}/latest"
  err "Or pin a version: TETHERX_VERSION=v1.5.0 sh install.sh"
  exit 1
}

OS="$(detect_os)"
ARCH="$(detect_arch)"
TAG="$(resolve_latest_tag)"
TAG="v${TAG#v}"
VERSION="${TAG#v}"
BASE_URL="${RELEASES_URL}/download/${TAG}"

TMPDIR_WORK="$(mktemp -d)"
cleanup() {
  rm -rf "$TMPDIR_WORK"
}
trap cleanup EXIT INT TERM

log "Detected platform: ${OS}/${ARCH}"
log "Release version:   ${TAG}"

CHECKSUMS_FILE="${TMPDIR_WORK}/SHA256SUMS.txt"
if ! download_file "${BASE_URL}/SHA256SUMS.txt" "$CHECKSUMS_FILE" 2>/dev/null; then
  err "SHA256SUMS.txt not found for release ${TAG}."
  err "Visit ${RELEASES_URL}/tag/${TAG} to inspect available assets."
  exit 1
fi

ASSET=""
if [ "$OS" = "linux" ]; then
  CANDIDATES="tetherx-linux-${ARCH}"
else
  CANDIDATES="tetherx-macos-${ARCH} tetherx-darwin-${ARCH}"
fi

for _cand in $CANDIDATES; do
  if download_file "${BASE_URL}/${_cand}" "${TMPDIR_WORK}/${_cand}" 2>/dev/null; then
    ASSET="$_cand"
    break
  fi
done

if [ -z "$ASSET" ]; then
  err "No standalone CLI binary asset found for ${OS}/${ARCH} in release ${TAG}."
  if [ "$OS" = "darwin" ]; then
    err "For macOS, download the universal app image instead:"
    err "  ${BASE_URL}/TetherX-${VERSION}-universal.dmg"
  fi
  err "Browse all release assets at: ${RELEASES_URL}/latest"
  exit 1
fi

BIN_PATH="${TMPDIR_WORK}/${ASSET}"
log "Downloaded ${ASSET}; verifying SHA-256 checksum..."

EXPECTED_SUM="$(awk -v name="$ASSET" '
  {
    f = $2
    sub(/^\*/, "", f)
    if (f == name) { print $1; exit }
  }
' "$CHECKSUMS_FILE")"

if [ -z "$EXPECTED_SUM" ]; then
  err "Checksum entry for ${ASSET} not found in SHA256SUMS.txt. Aborting install."
  exit 1
fi

ACTUAL_SUM="$(sha256_file "$BIN_PATH")"
if [ "$ACTUAL_SUM" != "$EXPECTED_SUM" ]; then
  err "SHA-256 checksum mismatch for ${ASSET}!"
  err "  expected: ${EXPECTED_SUM}"
  err "  actual:   ${ACTUAL_SUM}"
  exit 1
fi
log "SHA-256 verified: ${ACTUAL_SUM}"

chmod +x "$BIN_PATH"

TARGET_DIR="${TETHERX_INSTALL_DIR:-/usr/local/bin}"
INSTALL_TARGET="${TARGET_DIR}/tetherx"
USED_FALLBACK=0

if [ ! -d "$TARGET_DIR" ]; then
  if mkdir -p "$TARGET_DIR" 2>/dev/null; then
    :
  elif need_cmd sudo && sudo mkdir -p "$TARGET_DIR" 2>/dev/null; then
    :
  else
    TARGET_DIR="${HOME}/.local/bin"
    INSTALL_TARGET="${TARGET_DIR}/tetherx"
    mkdir -p "$TARGET_DIR"
    USED_FALLBACK=1
  fi
fi

if [ -w "$TARGET_DIR" ]; then
  cp "$BIN_PATH" "$INSTALL_TARGET"
  chmod 0755 "$INSTALL_TARGET"
elif [ -z "${TETHERX_INSTALL_DIR:-}" ] && need_cmd sudo && sudo -n true 2>/dev/null; then
  sudo cp "$BIN_PATH" "$INSTALL_TARGET"
  sudo chmod 0755 "$INSTALL_TARGET"
elif [ -z "${TETHERX_INSTALL_DIR:-}" ] && [ -t 0 ] && need_cmd sudo; then
  log "Requesting sudo to install to ${INSTALL_TARGET}..."
  sudo cp "$BIN_PATH" "$INSTALL_TARGET"
  sudo chmod 0755 "$INSTALL_TARGET"
else
  TARGET_DIR="${HOME}/.local/bin"
  INSTALL_TARGET="${TARGET_DIR}/tetherx"
  mkdir -p "$TARGET_DIR"
  cp "$BIN_PATH" "$INSTALL_TARGET"
  chmod 0755 "$INSTALL_TARGET"
  USED_FALLBACK=1
fi

chmod +x "$INSTALL_TARGET" 2>/dev/null || sudo chmod +x "$INSTALL_TARGET" 2>/dev/null || true

log "Installed TetherX ${TAG} to ${INSTALL_TARGET}"
if [ "$USED_FALLBACK" -eq 1 ] || [ "$TARGET_DIR" = "${HOME}/.local/bin" ]; then
  case ":${PATH}:" in
    *":${TARGET_DIR}:"*) ;;
    *)
      printf '\n%s\n' "Note: ${TARGET_DIR} is not in your PATH. Add it to your shell profile:"
      printf '  %s\n' "export PATH=\"${TARGET_DIR}:\$PATH\""
      ;;
  esac
fi

printf '\n%s\n' "Next steps:"
printf '  %s\n' "tetherx version"
printf '  %s\n' "tetherx open"
if [ "$OS" = "linux" ]; then
  printf '  %s\n' "Optional (full TUN routing): sudo tetherx setup-linux"
fi
