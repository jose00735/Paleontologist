#!/usr/bin/env bash
# Servo, which draws the window, is one shared library for several programs: https://github.com/jose00735/koroservo
# Is it on this computer? If not, this builds and installs it, once. Called by make-arch-package.sh.
set -euo pipefail
[ -e /usr/lib/libkoroservo.so.1 ] || [ -n "${KOROSERVO_LIB:-}" ] && exit 0
here="$(cd "$(dirname "$(readlink -f "$0")")" && pwd)"
# Next to this project, or a copy of its own.
for d in "$here"/../../koroservo "$here"/../../../koroservo "${XDG_CACHE_HOME:-$HOME/.cache}/koroservo"; do
  [ -x "$d/make-arch-package.sh" ] && break
done
[ -x "$d/make-arch-package.sh" ] || git clone --depth 1 https://github.com/jose00735/koroservo "$d"
echo "The shared library koroservo is missing: building and installing it first. That takes some minutes, only this time."
"$d/make-arch-package.sh" --install
