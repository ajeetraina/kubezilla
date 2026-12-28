#!/bin/sh
# Install the KubeZilla CLI (kz) from GitHub releases.
#
#   curl -fsSL https://raw.githubusercontent.com/ajeetraina/kubezilla/main/install.sh | sh
#
# Environment:
#   KZ_VERSION    release tag to install, e.g. v0.2.1 (default: latest)
#   INSTALL_DIR   where to put kz (default: /usr/local/bin if writable, else ~/.local/bin)
#
# If cosign is on your PATH, the installer also verifies the keyless Sigstore
# signature on checksums.txt before trusting it. See docs/verify.md.
set -eu

REPO="ajeetraina/kubezilla"

say() { printf '🦖 %s\n' "$*"; }
die() { printf 'kz install: %s\n' "$*" >&2; exit 1; }

need() { command -v "$1" >/dev/null 2>&1 || die "'$1' is required but not installed"; }
need curl
need tar
need uname

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$os" in
  linux|darwin) ;;
  *) die "unsupported OS '$os' — download kz manually from https://github.com/$REPO/releases/latest" ;;
esac

arch=$(uname -m)
case "$arch" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) die "unsupported architecture '$arch'" ;;
esac

version="${KZ_VERSION:-}"
if [ -z "$version" ]; then
  # Resolve "latest" via the release redirect (no API token or rate limit).
  version=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest" | sed 's#.*/tag/##')
  [ -n "$version" ] || die "could not determine the latest release"
fi
case "$version" in v*) ;; *) version="v$version" ;; esac

archive="kz_${version#v}_${os}_${arch}.tar.gz"
base="https://github.com/$REPO/releases/download/$version"
# Certificate identity of the release workflow that signs checksums.txt.
identity="^https://github\\.com/$REPO/\\.github/workflows/release\\.yaml@refs/tags/v"
issuer="https://token.actions.githubusercontent.com"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

say "downloading kz $version ($os/$arch)"
curl -fsSL -o "$tmp/$archive" "$base/$archive" || die "download failed: $base/$archive"
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt" || die "download failed: $base/checksums.txt"

if command -v cosign >/dev/null 2>&1; then
  if curl -fsSL -o "$tmp/checksums.txt.sigstore.json" "$base/checksums.txt.sigstore.json" 2>/dev/null; then
    cosign verify-blob \
      --bundle "$tmp/checksums.txt.sigstore.json" \
      --certificate-identity-regexp "$identity" \
      --certificate-oidc-issuer "$issuer" \
      "$tmp/checksums.txt" >/dev/null 2>&1 \
      || die "cosign could not verify the signature on checksums.txt for $version"
    say "signature verified (cosign)"
  else
    say "no signature published for $version; relying on the SHA-256 checksum"
  fi
fi

expected=$(grep " $archive\$" "$tmp/checksums.txt" | awk '{print $1}')
[ -n "$expected" ] || die "no checksum for $archive in checksums.txt"
if command -v sha256sum >/dev/null 2>&1; then
  actual=$(sha256sum "$tmp/$archive" | awk '{print $1}')
else
  actual=$(shasum -a 256 "$tmp/$archive" | awk '{print $1}')
fi
[ "$expected" = "$actual" ] || die "checksum mismatch for $archive"
say "checksum verified"

tar -xzf "$tmp/$archive" -C "$tmp" kz

dir="${INSTALL_DIR:-}"
if [ -z "$dir" ]; then
  if [ -w /usr/local/bin ]; then dir=/usr/local/bin; else dir="$HOME/.local/bin"; fi
fi
mkdir -p "$dir"
install -m 0755 "$tmp/kz" "$dir/kz"
say "installed $dir/kz"

case ":$PATH:" in
  *":$dir:"*) "$dir/kz" version ;;
  *) say "add $dir to your PATH:  export PATH=\"$dir:\$PATH\"" ;;
esac
