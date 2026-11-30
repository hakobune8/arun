#!/bin/sh
set -eu
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/pilot-B.XXXXXXXX")
trap 'rm -f "$tmp/pilot-config"; rmdir "$tmp"' EXIT
"$here/build.sh" "$tmp"
test "$(printf '%s\n' '{}' | "$tmp/pilot-config")" = '{"workers":1}'
test "$(printf '%s\n' '{"workers":2}' | "$tmp/pilot-config")" = '{"workers":2}'
