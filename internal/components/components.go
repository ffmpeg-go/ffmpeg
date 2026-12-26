// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or
// modify it under the terms of the GNU Lesser General Public
// License as published by the Free Software Foundation; either
// version 2.1 of the License, or (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
// Lesser General Public License for more details.

// Package components contains no code. A program that imports it gets all components of the core module, because each
// package registers its components when the program starts.
package components

import (
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/aac"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/ac3"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/adpcm"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/adx"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/apv"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/ass"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/av1"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/bitmapsub"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/bsf"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/captions"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/dca"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/dv"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/dvbsub"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/dvd"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/evc"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/flac"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/g722"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/g726"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/h261"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/h263"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/h264"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/hap"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/hevc"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/lame"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/lcevc"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/mjpeg"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/mpeg4video"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/mpegaudio"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/mpegenc"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/mpegvideo"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/opus"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/pcm"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/prores"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/rawvideo"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/smpte436"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/textsub"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/vorbis"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/vp3"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/vp9"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/vpx"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/vvc"
	_ "github.com/ffmpeg-go/ffmpeg/avcodec/wrapped"
	_ "github.com/ffmpeg-go/ffmpeg/avdevice/lavfi"
	_ "github.com/ffmpeg-go/ffmpeg/avfilter/flow"
	_ "github.com/ffmpeg-go/ffmpeg/avfilter/movie"
	_ "github.com/ffmpeg-go/ffmpeg/avfilter/picture"
	_ "github.com/ffmpeg-go/ffmpeg/avfilter/sound"
	_ "github.com/ffmpeg-go/ffmpeg/avfilter/source"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/aac"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/ac3"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/avi"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/caf"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/checksum"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/dts"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/dv"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/elementary"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/file"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/flac"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/flv"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/iamf"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/ivf"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/matroska"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/mov"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/mp3"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/mpegps"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/mpegts"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/null"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/nut"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/ogg"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/pcm"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/rawaudio"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/rawvideo"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/spdif"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/textsub"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/wav"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/yuv4mpeg"
)
