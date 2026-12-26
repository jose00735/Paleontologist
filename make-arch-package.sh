#!/usr/bin/env bash
# Builds the Arch package from the last commit.   make-arch-package.sh [--install]
#   --install   install it with pacman when it is ready (asks for your password)
# The first time it compiles Servo, a whole web engine: that takes some minutes and about 5 GB, on the system disk.
set -euo pipefail
cd "$(dirname "$(readlink -f "$0")")"
case "${1:-}" in ""|--install) ;; *) sed -n '2,3s/^# //p' "$0"; exit 1 ;; esac
[ -z "$(git status --porcelain)" ] || echo "Note: changes that are not committed are not in the package."
export PKGDEST="$PWD/dist" BUILDDIR="${BUILDDIR:-${XDG_CACHE_HOME:-$HOME/.cache}/paleontologist-package}"
export SRCDEST="$BUILDDIR/sources"
mkdir -p "$PKGDEST" "$SRCDEST"
(cd packaging/arch && makepkg -fsC)
f="$(cd packaging/arch && makepkg --packagelist)"
[ -f "$f" ] || { echo "The package was not built" >&2; exit 1; }
echo "Package: $f"
if [ "${1:-}" = --install ]; then sudo pacman -U "$f"; else echo "Install it with: sudo pacman -U '$f'"; fi
