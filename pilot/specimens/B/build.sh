#!/bin/sh
set -eu
test "$#" -eq 1 || { echo 'Usage: build.sh OUTPUT_DIRECTORY' >&2; exit 64; }
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
mkdir -p -- "$1"
out=$(CDPATH= cd -- "$1" && pwd)
test ! -e "$out/pilot-config"
xcrun --sdk macosx clang -Os -fobjc-arc -mmacosx-version-min=13.0 -Wl,-no_uuid \
    "$here/config.m" -framework Foundation -o "$out/pilot-config"
