#!/usr/bin/env bash
# Build the C version of FFmpeg with the C version of x264, which the x264 module is compared with.
#
# Usage: scripts/build-x264-reference.sh OUTPUT_DIR
#
# OUTPUT_DIR receives bin/ffmpeg.
# The script does nothing if OUTPUT_DIR already holds the program.
# CI uses the hash of this file as the cache key, so each change here causes a new build.
#
# The usual reference program does not contain x264, because x264 changes the usual codec of some file formats.
set -euo pipefail

readonly X264_COMMIT=b35605ace3ddf7c1a5d67a2eb553f034aef41d55
readonly X264_VERSION="r3222 b35605a"
readonly X264_URL="https://code.videolan.org/videolan/x264.git"
readonly VERSION=9.1
# This is the same archive as in build-reference.sh.
readonly SHA256=1a4d394ae63d190a526cd052eb4415c156b5c5e2df37efab41a7de0b8fde2433
readonly URL="https://ffmpeg.org/releases/ffmpeg-${VERSION}.tar.xz"
# Without -ffp-contract=off, the compiler joins multiplications and additions on ARM, and the results are different.
readonly FLAGS="-ffp-contract=off"

output=${1:?usage: build-x264-reference.sh OUTPUT_DIR}
mkdir -p "$output"
output=$(cd "$output" && pwd)

if [[ -x "$output/bin/ffmpeg" ]]; then
    echo "The reference build of x264 is already in $output"
    exit 0
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The commit identifies the contents, thus a checksum is not necessary.
git init --quiet "$work/x264"
cd "$work/x264"
for attempt in 1 2 3; do
    git fetch --quiet --depth 1 "$X264_URL" "$X264_COMMIT" && break
    sleep $((5 * attempt))
done
git checkout --quiet "$X264_COMMIT"
# The assembly code of x264 rounds some values differently. x264 also uses -ffast-math, with which the compiler changes the
# order of operations in a different way for each processor. Without this option, all processors give the same stream.
./configure --prefix="$work/libraries" --enable-static --enable-pic --disable-cli --disable-asm --disable-opencl --extra-cflags="$FLAGS -fno-fast-math"
# The script of x264 counts the commits to find its version, but there is only one commit here.
sed -i "s/^#define X264_VERSION .*/#define X264_VERSION \" $X264_VERSION\"/" x264_config.h
make -j"$(nproc)" install-lib-static

curl --fail --silent --show-error --location --retry 3 --output "$work/ffmpeg.tar.xz" "$URL"
echo "$SHA256  $work/ffmpeg.tar.xz" | sha256sum --check
tar --extract --file "$work/ffmpeg.tar.xz" --directory "$work"
cd "$work/ffmpeg-$VERSION"

# The tests need only these components. Without the other components, the build is much faster.
PKG_CONFIG_PATH="$work/libraries/lib/pkgconfig" ./configure --prefix="$output" --enable-gpl --enable-libx264 --pkg-config-flags=--static \
    --disable-autodetect --disable-asm --disable-doc --disable-debug --disable-ffplay --disable-everything \
    --extra-cflags="$FLAGS" --enable-protocol=file,pipe --enable-indev=lavfi \
    --enable-encoder=libx264,libx264rgb,rawvideo,wrapped_avframe --enable-decoder=h264,rawvideo,wrapped_avframe \
    --enable-parser=h264 --enable-demuxer=h264,mov,matroska,rawvideo \
    --enable-bsf=h264_mp4toannexb,extract_extradata,vp9_superframe,aac_adtstoasc,av1_metadata \
    --enable-muxer=mp4,mov,matroska,mpegts,flv,h264,nut,framemd5,rawvideo,null \
    --enable-filter=testsrc,testsrc2,noise,format,scale,null,setfield,setsar,setparams,tinterlace,select,fps,sidedata,settb,setpts,addroi
make -j"$(nproc)"
make install-progs
