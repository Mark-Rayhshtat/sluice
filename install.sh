#!/bin/sh
# Install the sluice CLI from a GitHub release (macOS or Linux, amd64 or arm64).
#
#   curl -fsSL https://raw.githubusercontent.com/Mark-Rayhshtat/sluice/main/install.sh | sh
#
# The script downloads the release archive and checksums.txt, checks the
# SHA-256 of the archive, and installs the binary. It does not use sudo.
#
# Environment:
#   SLUICE_VERSION      release tag to install, e.g. v0.1.0 (default: latest)
#   SLUICE_INSTALL_DIR  target directory (default: /usr/local/bin if writable,
#                       otherwise ~/.local/bin)
#   SLUICE_REPO         GitHub repository (default: Mark-Rayhshtat/sluice)
#   SLUICE_BASE_URL     release base URL, for testing (default:
#                       https://github.com/$SLUICE_REPO/releases)
#   SLUICE_DRY_RUN=1    print what would be installed and stop
set -eu

REPO="${SLUICE_REPO:-Mark-Rayhshtat/sluice}"
BASE="${SLUICE_BASE_URL:-https://github.com/$REPO/releases}"

say() { printf '%s\n' "$*"; }
die() { printf 'install.sh: %s\n' "$*" >&2; exit 1; }

need() { command -v "$1" >/dev/null 2>&1 || die "$1 is required"; }

need curl
need tar
need uname

case "$(uname -s)" in
  Linux)  os=linux ;;
  Darwin) os=darwin ;;
  *) die "unsupported operating system: $(uname -s) (macOS and Linux only)" ;;
esac

case "$(uname -m)" in
  x86_64|amd64)  arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) die "unsupported CPU architecture: $(uname -m) (amd64 and arm64 only)" ;;
esac

if command -v sha256sum >/dev/null 2>&1; then
  sha256() { sha256sum "$1" | cut -d ' ' -f 1; }
elif command -v shasum >/dev/null 2>&1; then
  sha256() { shasum -a 256 "$1" | cut -d ' ' -f 1; }
else
  die "sha256sum or shasum is required"
fi

version="${SLUICE_VERSION:-}"
if [ -z "$version" ]; then
  # /releases/latest redirects to /releases/tag/<tag>.
  url="$(curl -fsSL -o /dev/null -w '%{url_effective}' "$BASE/latest")" ||
    die "cannot find the latest release at $BASE/latest"
  version="${url##*/}"
fi
case "$version" in
  v*) ;;
  *) die "version must look like v0.1.0, got: $version" ;;
esac

archive="sluice_${version#v}_${os}_${arch}.tar.gz"
download="$BASE/download/$version"

if [ -n "${SLUICE_INSTALL_DIR:-}" ]; then
  dir="$SLUICE_INSTALL_DIR"
elif [ -w /usr/local/bin ]; then
  dir=/usr/local/bin
else
  dir="$HOME/.local/bin"
fi

say "sluice $version for $os/$arch"
say "  archive:  $download/$archive"
say "  install:  $dir/sluice"
if [ "${SLUICE_DRY_RUN:-}" = 1 ]; then
  say "dry run: nothing downloaded or installed"
  exit 0
fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT INT TERM

curl -fsSL -o "$tmp/$archive" "$download/$archive" || die "download failed: $download/$archive"
curl -fsSL -o "$tmp/checksums.txt" "$download/checksums.txt" || die "download failed: $download/checksums.txt"

want="$(grep "  $archive\$" "$tmp/checksums.txt" | cut -d ' ' -f 1)"
[ -n "$want" ] || die "$archive is not listed in checksums.txt"
got="$(sha256 "$tmp/$archive")"
[ "$got" = "$want" ] || die "checksum mismatch for $archive (expected $want, got $got)"
say "checksum ok"

tar -xzf "$tmp/$archive" -C "$tmp" sluice || die "the archive has no sluice binary"
mkdir -p "$dir"
mv "$tmp/sluice" "$dir/sluice"
chmod 755 "$dir/sluice"
say "installed $dir/sluice"

case ":$PATH:" in
  *":$dir:"*) ;;
  *) say "note: $dir is not in your PATH; add it, for example: export PATH=\"$dir:\$PATH\"" ;;
esac
say "run: sluice version"
