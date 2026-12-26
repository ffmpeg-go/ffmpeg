#!/usr/bin/env bash
# Make the recorded audio streams in avcodec/*/testdata again.
#
# Usage: scripts/make-recordings.sh FFMPEG RECORD [CODEC]...
#   FFMPEG  The program from the C version of FFmpeg. Refer to scripts/build-reference.sh.
#   RECORD  The program from internal/codectest/testdata/record.c.
#   CODEC   The names of the directories to change. Without names, the script changes all of them.
#
# The sound is artificial: some tones and some noise. The encoders of the C version make the streams.
set -euo pipefail

ffmpeg=$1 record=$2
shift 2
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -r "$work"' EXIT
codecs=" $* "

# record_stream CODEC NAME FORMAT RATE LAYOUT SECONDS [OUTPUT OPTION]...
# It encodes a sound and records the stream.
record_stream() {
  local codec=$1 name=$2 format=$3 rate=$4 layout=$5 seconds=$6
  shift 6
  if [[ $codecs != "  " && $codecs != *" $codec "* ]]; then
    return
  fi
  local directory=$root/avcodec/$codec/testdata
  mkdir -p "$directory"
  local tone='0.4*sin(2*PI*t*(300+2000*t))*exp(-6*t)+0.2*sin(2*PI*t*1234+ch)+0.02*(random(ch)-0.5)'
  local channels='mono:1 stereo:2 4.0:4 5.1:6 5.1(side):6 7.1:8' count=1 item
  for item in $channels; do
    if [[ ${item%:*} == "$layout" ]]; then
      count=${item#*:}
    fi
  done
  local expressions='' i
  for ((i = 0; i < count; i++)); do
    expressions+="${expressions:+|}${tone//ch/$i}"
  done
  "$ffmpeg" -hide_banner -loglevel error -y -f lavfi -i "aevalsrc=exprs='$expressions':s=$rate:c='$layout':d=$seconds" \
    -fflags +bitexact -flags:a +bitexact -strict experimental "$@" -f "$format" "$work/file"
  "$record" "$work/file" "$directory/$name" 0 f "$format"
  rm "$directory/$name.raw"
}

record_stream alac s16_stereo mov 44100 stereo 0.1 -c:a alac -sample_fmt s16p
record_stream alac s24_stereo mov 48000 stereo 0.05 -c:a alac -sample_fmt s32p
record_stream alac s16_5.1 mov 48000 5.1 0.05 -c:a alac -sample_fmt s16p
record_stream alac s16_raw mov 44100 mono 0.05 -c:a alac -sample_fmt s16p -compression_level 0
record_stream tta u8_mono tta 22050 mono 0.2 -c:a tta -sample_fmt u8
record_stream tta s16_stereo tta 44100 stereo 0.1 -c:a tta -sample_fmt s16
record_stream tta s24_5.1 tta 48000 5.1 0.03 -c:a tta -sample_fmt s32
record_stream wavpack u8_stereo wv 22050 stereo 0.2 -c:a wavpack -sample_fmt u8p
record_stream wavpack s16_stereo wv 44100 stereo 0.1 -c:a wavpack -sample_fmt s16p
record_stream wavpack s16_high wv 44100 stereo 0.1 -c:a wavpack -sample_fmt s16p -compression_level 5
record_stream wavpack s32_mono wv 48000 mono 0.05 -c:a wavpack -sample_fmt s32p
record_stream wavpack flt_stereo wv 48000 stereo 0.03 -c:a wavpack -sample_fmt fltp
record_stream wavpack s16_5.1 wv 48000 5.1 0.03 -c:a wavpack -sample_fmt s16p
record_stream mlp mlp_s16_stereo mlp 44100 stereo 0.1 -c:a mlp -sample_fmt s16p
record_stream mlp mlp_s24_5.1 mlp 48000 5.1 0.04 -c:a mlp -sample_fmt s32p
record_stream mlp truehd_s16_stereo truehd 48000 stereo 0.08 -c:a truehd -sample_fmt s16p
record_stream mlp truehd_s24_5.1 truehd 96000 '5.1(side)' 0.03 -c:a truehd -sample_fmt s32p
record_stream wma v1_mono asf 22050 mono 0.4 -c:a wmav1 -b:a 32k
record_stream wma v1_stereo asf 44100 stereo 0.2 -c:a wmav1 -b:a 128k
record_stream wma v2_noise asf 44100 stereo 0.3 -c:a wmav2 -b:a 48k
record_stream wma v2_stereo asf 44100 stereo 0.2 -c:a wmav2 -b:a 192k
record_stream wma v2_16k asf 16000 mono 0.5 -c:a wmav2 -b:a 24k

# WMA Pro, WMA Lossless and XMA have no encoder. A test makes files with random numbers that are correct for the decoders.
if [[ $codecs == "  " || $codecs == *" wma "* ]]; then
  mkdir "$work/random"
  (cd "$root" && WMA_STREAMS=$work/random go test -count=1 -run TestMakeStreams ./avcodec/wma)
  for file in "$work"/random/*; do
    name=$root/avcodec/wma/testdata/$(basename "$file")
    "$record" "$file" "$name" 0 f wav
    rm "$name.raw"
  done
fi
