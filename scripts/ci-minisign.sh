#!/usr/bin/env bash
# Installs minisign on a CI runner from its pinned upstream release, checked
# against the checksum below, with bounded network waits: an apt mirror once
# held the test job for 2 h. The checksum is that of the archive whose
# signature verified with the minisign author's key on 2026-10-26 (macOS's
# on 2026-12-15).
#
#   scripts/ci-minisign.sh
set -euo pipefail

command -v minisign >/dev/null && exit 0

version=0.12
case "$(uname -s) $(uname -m)" in
"Linux x86_64") asset=linux.tar.gz bin=minisign-linux/x86_64/minisign ;;
"Linux aarch64") asset=linux.tar.gz bin=minisign-linux/aarch64/minisign ;;
"Darwin arm64") asset=macos.zip bin=minisign ;;
*) echo "ci-minisign.sh: no minisign build for $(uname -s) $(uname -m)" >&2; exit 1 ;;
esac
case "$asset" in
linux.tar.gz) sha256=9a599b48ba6eb7b1e80f12f36b94ceca7c00b7a5173c95c3efc88d9822957e73 ;;
macos.zip) sha256=89000b19535765f9cffc65a65d64a820f433ef6db8020667f7570e06bf6aac63 ;;
esac

dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
curl -fsSL --connect-timeout 20 --max-time 120 --retry 3 \
  -o "$dir/minisign.$asset" \
  "https://github.com/jedisct1/minisign/releases/download/$version/minisign-$version-$asset"
if command -v sha256sum >/dev/null; then sum=(sha256sum); else sum=(shasum -a 256); fi # macOS has shasum
echo "$sha256  $dir/minisign.$asset" | "${sum[@]}" -c - >/dev/null
case "$asset" in
*.zip) unzip -q "$dir/minisign.$asset" "$bin" -d "$dir" ;;
*) tar -xzf "$dir/minisign.$asset" -C "$dir" "$bin" 2>/dev/null ;;
esac
sudo mkdir -p /usr/local/bin
sudo install -m 0755 "$dir/$bin" /usr/local/bin/minisign
minisign -v
