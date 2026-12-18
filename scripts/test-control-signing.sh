#!/bin/bash
# Synthetic key only. Package from HEAD, never read a user's keyring.
set -euo pipefail
umask 077
tmp=$(mktemp -d /tmp/arun-synthetic.XXXXXXXX)
export GNUPGHOME="$tmp"
cleanup() {
  gpgconf --homedir "$tmp" --kill gpg-agent || true
  rm -rf -- "$tmp"
}
trap cleanup EXIT
name='ARUN Synthetic'
gpg --batch --pinentry-mode loopback --passphrase '' --quick-generate-key "$name <fixture@example.invalid>" rsa2048 sign 1d
gpg --batch --pinentry-mode loopback --passphrase '' --export-secret-keys "$name" > "$tmp/sec.gpg"
gpg --export "$name" > "$tmp/pub.gpg"
digest=$(printf '%064d' 1)
ruby scripts/package-final-chart.rb --control --image "registry.invalid/arun@sha256:$digest" --key "$name" --keyring "$tmp/sec.gpg" --output "$tmp/bundle"
files=("$tmp"/bundle/*.tgz)
chart=${files[0]}
helm verify --keyring "$tmp/pub.gpg" "$chart"
render() {
  helm template demo "$chart" --set-string "migrationDigest=$digest,publicOrigin=https://web.invalid,gitHost=github,authSecret=fixture,claimA=vol-a,claimB=vol-b" "$@"
}
render > "$tmp/render"
grep -F "registry.invalid/arun@sha256:$digest" "$tmp/render"
render --set-string 'nativeTransportProjects[0]=alpha' > "$tmp/transport"
test "$(grep -Fc 'mountPath: "/run/arun-native/alpha"' "$tmp/transport")" -eq 2
if render --set-string "image=registry.invalid/arun@sha256:$(printf '%064d' 2)" > "$tmp/rejected" 2>&1; then exit 1; fi
grep -F 'image differs from the signed control chart' "$tmp/rejected"
printf x >> "$chart"
if helm verify --keyring "$tmp/pub.gpg" "$chart" > "$tmp/bad" 2>&1; then exit 1; fi
grep -F "sha256 sum does not match" "$tmp/bad"
