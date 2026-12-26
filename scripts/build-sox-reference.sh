#!/usr/bin/env bash
# Build the C version of SoX that the sox module is compared with.
#
# Usage: scripts/build-sox-reference.sh OUTPUT_DIR
#
# OUTPUT_DIR receives bin/sox_ng.
# The script does nothing if OUTPUT_DIR already holds the program.
# CI uses the hash of this file as the cache key, so each change here causes a new build.
set -euo pipefail

readonly VERSION=14.9.0.1
# This is the source archive of Debian. The signed file sox-ng_14.9.0.1+ds1-1.dsc gives these two checksums.
readonly SHA1=be715512bbb5cebf4e8a6708565813c613c8e5bf
readonly SHA256=15b119d7aa4cf9479d57b4b211e0932e0d583d027057d0973e39b11b2ef5d966
readonly URLS=(
    "https://deb.debian.org/debian/pool/main/s/sox-ng/sox-ng_${VERSION}+ds1.orig.tar.xz"
    "https://snapshot.debian.org/file/$SHA1" # This address stays when Debian moves to a new version.
)
readonly SPEEX_VERSION=1.2.1
readonly SPEEX_SHA256=8c777343e4a6399569c72abc38a95b24db56882c83dbdb6c6424a5f4aeb54d3d
readonly SPEEX_URLS=(
    "https://downloads.xiph.org/releases/speex/speexdsp-$SPEEX_VERSION.tar.gz"
    "https://deb.debian.org/debian/pool/main/s/speexdsp/speexdsp_$SPEEX_VERSION.orig.tar.gz"
)
# Without -ffp-contract=off, the compiler joins multiplications and additions on ARM, and the results are different.
readonly FLAGS="-O2 -ffp-contract=off"

# unpack downloads a source archive, checks it, and unpacks it into $work/NAME.
#
# Usage: unpack NAME SHA256 URL...
unpack() {
    local name=$1 checksum=$2 url
    shift 2
    for url in "$@"; do
        if curl --fail --silent --show-error --location --retry 3 --output "$work/$name.tar" "$url"; then
            break
        fi
    done
    echo "$checksum  $work/$name.tar" | sha256sum --check
    mkdir "$work/$name"
    tar --extract --file "$work/$name.tar" --directory "$work/$name" --strip-components=1
}

output=${1:?usage: build-sox-reference.sh OUTPUT_DIR}
mkdir -p "$output"
output=$(cd "$output" && pwd)

if [[ -x "$output/bin/sox_ng" ]]; then
    echo "The reference build of SoX is already in $output"
    exit 0
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# This library is for the effect speexdsp.
unpack speex "$SPEEX_SHA256" "${SPEEX_URLS[@]}"
(
    cd "$work/speex"
    ./configure --prefix="$work/libraries" --disable-shared --disable-examples CFLAGS="$FLAGS"
    make -j"$(nproc)" install
)

unpack source "$SHA256" "${URLS[@]}"
cd "$work/source"

# The archive of Debian does not contain these two libraries, and the effects do not need them.
sed -i 's/ libebur128 / /; s/ libgsm / /' Makefile.am
sed -i 's, libebur128/Makefile libgsm/Makefile , ,' configure.ac
# With static libraries, the program does not need other packages. CI does not install them if the program is in the cache.
sed -i 's/ -lgsm"/ -l:libgsm.a"/; s/ -lpng -lz"/ -l:libpng.a -l:libz.a"/' configure.ac
autoreconf --install

./configure --prefix="$output" --disable-shared --disable-openmp --without-libltdl --without-magic \
    --without-fftw --without-ladspa --without-ffmpeg --without-ebur128 \
    CFLAGS="$FLAGS" CPPFLAGS="-I$work/libraries/include" LDFLAGS="-L$work/libraries/lib"
make -j"$(nproc)" SUBDIRS="libdolbyb lpc10 src"
install -D src/sox_ng "$output/bin/sox_ng"
