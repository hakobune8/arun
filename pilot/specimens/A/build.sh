#!/bin/sh
set -eu
test "$#" -eq 1 || { echo 'Usage: build.sh OUTPUT_DIRECTORY' >&2; exit 64; }
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
mkdir -p -- "$1"
out=$(CDPATH= cd -- "$1" && pwd)
app="$out/PilotCounter.app"
mkdir -- "$app"
mkdir -p -- "$app/Contents/MacOS"
cp "$here/Info.plist" "$app/Contents/Info.plist"
xcrun --sdk macosx clang -Os -fobjc-arc -mmacosx-version-min=13.0 -Wl,-no_uuid \
    "$here/main.m" "$here/counter.c" -framework AppKit -o "$app/Contents/MacOS/PilotCounter"
/usr/bin/codesign --force --sign - --timestamp=none --identifier local.arun.pilot.counter "$app"
