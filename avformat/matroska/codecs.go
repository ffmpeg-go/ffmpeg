// The codecs in Matroska files
// Copyright (c) 2003-2008 The FFmpeg project
//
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

// Ported to Go from libavformat/matroska.c, libavformat/matroska.h and libavformat/matroskadec.c in FFmpeg 9.1.

package matroska

import (
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

// codecName connects a codec with its name in a file.
type codecName struct {
	name string
	id   avcodec.ID
}

// codecNames lists the codecs. A name can occur several times, and the first codec is the usual one. A name in a file can
// have more text at its end.
var codecNames = parseCodecNames(`
A_AAC: aac
A_AC3: ac3
A_ALAC: alac
A_ATRAC/AT1: atrac1
A_DTS: dts
A_EAC3: eac3
A_FLAC: flac
A_MLP: mlp
A_MPEG/L2: mp2
A_MPEG/L1: mp1
A_MPEG/L3: mp3
A_OPUS: opus
A_OPUS/EXPERIMENTAL: opus
A_PCM/FLOAT/IEEE: pcm_f32le
A_PCM/FLOAT/IEEE: pcm_f64le
A_PCM/INT/BIG: pcm_s16be
A_PCM/INT/BIG: pcm_s24be
A_PCM/INT/BIG: pcm_s32be
A_PCM/INT/LIT: pcm_s16le
A_PCM/INT/LIT: pcm_s24le
A_PCM/INT/LIT: pcm_s32le
A_PCM/INT/LIT: pcm_u8
A_QUICKTIME/QDMC: qdmc
A_QUICKTIME/QDM2: qdm2
A_REAL/14_4: ra_144
A_REAL/28_8: ra_288
A_REAL/ATRC: atrac3
A_REAL/COOK: cook
A_REAL/SIPR: sipr
A_TRUEHD: truehd
A_TTA1: tta
A_VORBIS: vorbis
A_WAVPACK4: wavpack
D_WEBVTT/SUBTITLES: webvtt
D_WEBVTT/CAPTIONS: webvtt
D_WEBVTT/DESCRIPTIONS: webvtt
D_WEBVTT/METADATA: webvtt
S_TEXT/UTF8: subrip
S_TEXT/UTF8: text
S_TEXT/ASCII: text
S_TEXT/ASS: ass
S_TEXT/SSA: ass
S_TEXT/USF: usf
S_KATE: kate
S_ASS: ass
S_SSA: ass
S_VOBSUB: dvd_subtitle
S_DVBSUB: dvb_subtitle
S_HDMV/PGS: hdmv_pgs_subtitle
S_HDMV/TEXTST: hdmv_text_subtitle
S_ARIBSUB: arib_caption
V_AV1: av1
V_AVS2: avs2
V_AVS3: avs3
V_DIRAC: dirac
V_FFV1: ffv1
V_JPEG2000: jpeg2000
V_MJPEG: mjpeg
V_MPEG1: mpeg1video
V_MPEG2: mpeg2video
V_MPEG4/ISO/ASP: mpeg4
V_MPEG4/ISO/AP: mpeg4
V_MPEG4/ISO/SP: mpeg4
V_MPEG4/ISO/AVC: h264
V_MPEGH/ISO/HEVC: hevc
V_MPEGI/ISO/VVC: vvc
V_MPEG4/MS/V3: msmpeg4v3
V_PRORES: prores
V_REAL/RV10: rv10
V_REAL/RV20: rv20
V_REAL/RV30: rv30
V_REAL/RV40: rv40
V_SNOW: snow
V_THEORA: theora
V_UNCOMPRESSED: rawvideo
V_VP8: vp8
V_VP9: vp9
`)

// webMCodecs lists the codecs that a WebM file can have.
var webMCodecs = []avcodec.ID{avcodec.VP8, avcodec.VP9, avcodec.AV1, avcodec.Vorbis, avcodec.Opus, avcodec.WebVTT}

// parseCodecNames reads a table of names. Each line has a name, a colon and a codec.
//
// Parameters:
//   - table: the text.
func parseCodecNames(table string) (names []codecName) {
	for line := range strings.Lines(strings.TrimSpace(table)) {
		name, id, _ := strings.Cut(strings.TrimSpace(line), ": ")
		names = append(names, codecName{name, avcodec.ID(id)})
	}
	return names
}

// findCodec returns the codec for a name in a file, or [avcodec.None].
//
// Parameters:
//   - name: the name.
//   - table: the names that are possible. The function compares only the start of the name.
func findCodec(name string, table []codecName) avcodec.ID {
	for _, c := range table {
		if strings.HasPrefix(name, c.name) {
			return c.id
		}
	}
	return avcodec.None
}

// pictureTypes and attachmentTypes list the MIME types of attachments that have a codec.
var (
	pictureTypes = []codecName{
		{"image/gif", avcodec.GIF}, {"image/jpeg", avcodec.MJPEG}, {"image/png", avcodec.PNG}, {"image/tiff", "tiff"},
	}
	attachmentTypes = []codecName{
		{"application/x-truetype-font", "ttf"}, {"application/x-font", "ttf"}, {"application/vnd.ms-opentype", "otf"},
		{"binary", avcodec.BinaryData},
	}
)

// stereoMode describes how one track contains the pictures for both eyes.
type stereoMode struct {
	name                  string
	layout                avcodec.StereoType
	inverted              bool
	halfWidth, halfHeight bool // The picture for each eye has only half of the width or of the height.
	webM                  bool // The mode is possible in WebM files.
	unsupported           bool // There is no layout for the mode.
}

// stereoModes lists the modes. The position in the list is the number in the file.
var stereoModes = []stereoMode{
	{name: "mono", webM: true},
	{name: "left_right", layout: avcodec.StereoSideBySide, halfWidth: true, webM: true},
	{name: "bottom_top", layout: avcodec.StereoTopBottom, inverted: true, halfHeight: true, webM: true},
	{name: "top_bottom", layout: avcodec.StereoTopBottom, halfHeight: true, webM: true},
	{name: "checkerboard_rl", layout: avcodec.StereoCheckerboard, inverted: true},
	{name: "checkerboard_lr", layout: avcodec.StereoCheckerboard},
	{name: "row_interleaved_rl", layout: avcodec.StereoLines, inverted: true, halfHeight: true},
	{name: "row_interleaved_lr", layout: avcodec.StereoLines, halfHeight: true},
	{name: "col_interleaved_rl", layout: avcodec.StereoColumns, inverted: true, halfWidth: true},
	{name: "col_interleaved_lr", layout: avcodec.StereoColumns, halfWidth: true},
	{name: "anaglyph_cyan_red", unsupported: true},
	{name: "right_left", layout: avcodec.StereoSideBySide, inverted: true, halfWidth: true, webM: true},
	{name: "anaglyph_green_magenta", unsupported: true},
	{name: "block_lr", layout: avcodec.StereoFrameSequence},
	{name: "block_rl", layout: avcodec.StereoFrameSequence, inverted: true},
}

// planeNames lists the types of the tracks that are a part of a stereoscopic track.
var planeNames = []string{"left", "right", "background"}

// These are the types of a track.
const (
	trackVideo    = 0x01
	trackAudio    = 0x02
	trackSubtitle = 0x11
	trackMetadata = 0x21
)

// These are the methods to compress a track.
const (
	compressZlib = iota
	compressBzip2
	compressLZO
	compressHeader // Each block starts with the same bytes, and the file does not contain them.
)

// These are the values of the element for interlaced video.
const (
	interlaced  = 1
	progressive = 2
)

// These are the units of the display size.
const (
	displayPixels  = 0
	displayUnknown = 4
)

// These are the types of a projection.
const (
	projectionRectangular = iota
	projectionEquirectangular
	projectionCubeMap
)

// These are the types of additional data in a block.
const (
	additionDefault = 0 // The value of the mapping is the type.
	additionOpaque  = 1 // The data depends on the codec.
	additionT35     = 4 // The data is a message in the format ITU-T T.35.

	additionDolbyVision    = 0x64766343 // dvcC
	additionDolbyVisionNew = 0x64767643 // dvvC
	additionHEVC           = 0x68766345 // hvcE
)

// These are the codes at the start of a message in the format ITU-T T.35.
const (
	countryUS = 0xB5
	countryUK = 0xB4

	providerSamsung = 0x003C
	providerSMPTE   = 0x0090
	providerVNova   = 0x5000
)
