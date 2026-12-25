#!/usr/bin/env bash
# Run tests of FATE, the test suite of FFmpeg, with the commands of the port.
#
# Usage: scripts/fate.sh SOURCE_DIR SAMPLES_DIR WORK_DIR TARGET...
#
# SOURCE_DIR contains the source code of FFmpeg 9.1.
# SAMPLES_DIR contains the files from https://fate-suite.ffmpeg.org, or a part of them.
# WORK_DIR receives the C version, which makes the input files of the tests. The script builds it only one time.
# TARGET is a target of the makefile of FFmpeg, such as fate-mp3 or fate-list.
set -euo pipefail

if (($# < 4)); then
    echo "usage: fate.sh SOURCE_DIR SAMPLES_DIR WORK_DIR TARGET..." >&2
    exit 1
fi
source=$(cd "$1" && pwd)
samples=$(cd "$2" && pwd)
mkdir -p "$3"
work=$(cd "$3" && pwd)
shift 3

export GOEXPERIMENT=${GOEXPERIMENT-simd} CGO_ENABLED=0
cd "$(dirname "$0")/.."

# The tests start the programs in this directory, not the programs of the C version.
port=$work/port
mkdir -p "$port"/{libavcodec,libavformat}/tests "$work/c"
ln -sfn "$work/c/tests" "$port/tests"
go build -o "$port/" ./cmd/ffmpeg ./cmd/ffprobe ./tools/cmd/fatetest
for name in id3v2 id3v2chap id3v2enc seek; do
    ln -sf "$port/fatetest" "$port/libavformat/tests/$name"
done
ln -sf "$port/fatetest" "$port/libavcodec/tests/mpegaudiodecheader"

cd "$work/c"
if [[ ! -x ffmpeg ]]; then
    "$source/configure" --enable-gpl --disable-autodetect --enable-zlib --enable-bzlib \
        --disable-doc --disable-ffplay --disable-debug --samples="$samples"
    make -j"$(nproc)"
fi
make -k -j"$(nproc)" "$@" TARGET_PATH="$port"
