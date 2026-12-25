#!/usr/bin/env bash
# Build the C version of FFmpeg that the port is compared with.
#
# Usage: scripts/build-reference.sh OUTPUT_DIR
#
# OUTPUT_DIR receives bin/ffmpeg, bin/ffprobe and config_components.h.
# The script does nothing if OUTPUT_DIR already holds a complete build.
# CI uses the hash of this file as the cache key, so each change here causes a new build.
set -euo pipefail

readonly VERSION=9.1
# The archive with this checksum has a good signature from the FFmpeg release key
# FCF986EA15E6E293A5644F10B4322F04D67658D8.
readonly SHA256=1a4d394ae63d190a526cd052eb4415c156b5c5e2df37efab41a7de0b8fde2433
readonly URL="https://ffmpeg.org/releases/ffmpeg-${VERSION}.tar.xz"

output=${1:?usage: build-reference.sh OUTPUT_DIR}
mkdir -p "$output"
output=$(cd "$output" && pwd)

if [[ -x "$output/bin/ffmpeg" && -x "$output/bin/ffprobe" && -f "$output/config_components.h" ]]; then
    echo "The reference build is already in $output"
    exit 0
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

curl --fail --silent --show-error --location --retry 3 --output "$work/ffmpeg.tar.xz" "$URL"
echo "$SHA256  $work/ffmpeg.tar.xz" | sha256sum --check
tar --extract --file "$work/ffmpeg.tar.xz" --directory "$work"
cd "$work/ffmpeg-$VERSION"

# --disable-autodetect keeps the component list the same on each machine.
# This list is the "builtin" column of the parity ledger.
./configure --prefix="$output" --enable-gpl --disable-autodetect --enable-zlib --enable-bzlib \
    --disable-doc --disable-ffplay --disable-debug
make -j"$(nproc)"
make install-progs
cp config_components.h "$output/"
