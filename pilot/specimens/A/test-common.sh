#!/bin/sh
set -eu
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/pilot-A.XXXXXXXX")
trap 'rm -f "$tmp/check"; rmdir "$tmp"' EXIT
xcrun --sdk macosx clang -std=c11 -Wall -Wextra -Werror \
    "$here/counter.c" "$here/check_counter.c" -o "$tmp/check"
"$tmp/check"
