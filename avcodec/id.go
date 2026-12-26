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

// Ported to Go from libavcodec/utils.c in FFmpeg 9.1.

package avcodec

// ID identifies a codec. It is the name of the codec in FFmpeg, such as "pcm_s16le".
type ID string

// These identifiers occur in several packages.
const (
	None     ID = "none"
	RawVideo ID = "rawvideo"
	// WrappedFrame is for packets that contain a frame of the program. A file cannot contain it.
	WrappedFrame ID = "wrapped_avframe"

	PCMS16LE ID = "pcm_s16le"
	PCMS24LE ID = "pcm_s24le"
	PCMS32LE ID = "pcm_s32le"
	PCMS64LE ID = "pcm_s64le"
	PCMU8    ID = "pcm_u8"
	PCMF16LE ID = "pcm_f16le"
	PCMF24LE ID = "pcm_f24le"
	PCMF32LE ID = "pcm_f32le"
	PCMF64LE ID = "pcm_f64le"
	PCMAlaw  ID = "pcm_alaw"
	PCMMulaw ID = "pcm_mulaw"

	MP1     ID = "mp1"
	MP2     ID = "mp2"
	MP3     ID = "mp3"
	AAC     ID = "aac"
	AACLATM ID = "aac_latm"
	AC3     ID = "ac3"
	EAC3    ID = "eac3"
	DTS     ID = "dts"
	TrueHD  ID = "truehd"
	MLP     ID = "mlp"
	FLAC    ID = "flac"
	ALAC    ID = "alac"
	Opus    ID = "opus"
	Vorbis  ID = "vorbis"
	Speex   ID = "speex"

	MPEG1Video ID = "mpeg1video"
	MPEG2Video ID = "mpeg2video"
	MPEG4      ID = "mpeg4"
	MJPEG      ID = "mjpeg"
	LJPEG      ID = "ljpeg" // Lossless JPEG.
	AMV        ID = "amv"
	SpeedHQ    ID = "speedhq"
	JPEGLS     ID = "jpegls"
	IPU        ID = "ipu"
	Lagarith   ID = "lagarith"
	H261       ID = "h261"
	H263       ID = "h263"
	H263P      ID = "h263p" // H.263+.
	FLV1       ID = "flv1"  // Flash video.
	RV10       ID = "rv10"  // RealVideo 1.
	RV20       ID = "rv20"  // RealVideo 2.
	MSMPEG4V2  ID = "msmpeg4v2"
	MSMPEG4V3  ID = "msmpeg4v3"
	WMV1       ID = "wmv1"
	WMV2       ID = "wmv2"
	H264       ID = "h264"
	HEVC       ID = "hevc"
	LCEVC      ID = "lcevc"
	APV        ID = "apv"
	VVC        ID = "vvc"
	EVC        ID = "evc"
	AV1        ID = "av1"
	VP8        ID = "vp8"
	VP9        ID = "vp9"
	VC1        ID = "vc1"
	Theora     ID = "theora"
	ProRes     ID = "prores"
	JPEG2000   ID = "jpeg2000"
	PNG        ID = "png"
	GIF        ID = "gif"

	SubRip      ID = "subrip"
	ASS         ID = "ass"
	WebVTT      ID = "webvtt"
	Text        ID = "text"
	MovText     ID = "mov_text"
	DVDSubtitle ID = "dvd_subtitle"
	DVBSubtitle ID = "dvb_subtitle"
	DVBTeletext ID = "dvb_teletext"
	PGSSubtitle ID = "hdmv_pgs_subtitle"

	BinaryData ID = "bin_data"
)
