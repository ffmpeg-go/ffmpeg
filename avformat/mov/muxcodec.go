// Codes of the codecs in MP4 files for the output
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/movenc.c in FFmpeg 9.1.

package mov

import (
	"fmt"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are codes that the muxer compares with the code of a track.
var (
	tagIPCM      = avformat.MakeTag("ipcm") // PCM with integers in MP4.
	tagFPCM      = avformat.MakeTag("fpcm") // PCM with floating-point numbers in MP4.
	tagIAMF      = avformat.MakeTag("iamf")
	tagMP4A      = avformat.MakeTag("mp4a")
	tagMP4V      = avformat.MakeTag("mp4v")
	tagMP4S      = avformat.MakeTag("mp4s")
	tagHint      = avformat.MakeTag("rtp ")
	tagTimecode  = avformat.MakeTag("tmcd")
	tagGoPro     = avformat.MakeTag("gpmd")
	tagPlainText = avformat.MakeTag("text")
	tagTTML      = avformat.MakeTag("stpp") // TTML in MP4.
	tagTTMLISM   = avformat.MakeTag("dfxp") // TTML for Smooth Streaming.
	tagRaw       = avformat.MakeTag("raw ")
	tagHVC1      = avformat.MakeTag("hvc1") // HEVC without parameter sets in the packets.
	tagTX3G      = avformat.MakeTag("tx3g")
	tagEIA608    = avformat.MakeTag("c608")
	tagEIA708    = avformat.MakeTag("c708")
)

// These tables contain the codes of the different formats.
var (
	mp4Tags = avformat.ParseTags(`
mpeg4: mp4v
h264: avc1 avc3
hevc: hev1 hvc1 dvh1
vvc: vvc1 vvi1
evc: evc1
lcevc: lvc1
apv: apv1
mpeg2video: mp4v
mpeg1video: mp4v
mjpeg: mp4v
png: mp4v
jpeg2000: mp4v
vc1: vc-1
dirac: drac
tscc2: mp4v
vp9: vp09
av1: av01 dav1
aac: mp4a
apple_apac: apac
alac: alac
mp4als: mp4a
mp3: mp4a
mp2: mp4a
ac3: ac-3
eac3: ec-3
dts: mp4a
truehd: mlpa
flac: fLaC
opus: Opus
vorbis: mp4a
qcelp: mp4a
evrc: mp4a
dvd_subtitle: mp4s
mov_text: tx3g
bin_data: gpmd
mpegh_3d_audio: mhm1
ttml: stpp dfxp
ffv1: FFV1
pcm_s16be: ipcm
pcm_s16le: ipcm
pcm_s24be: ipcm
pcm_s24le: ipcm
pcm_s32be: ipcm
pcm_s32le: ipcm
pcm_f32be: fpcm
pcm_f32le: fpcm
pcm_f64be: fpcm
pcm_f64le: fpcm
avs3: avs3
`)
	mobileTags = avformat.ParseTags(`
h263: s263
h264: avc1
mpeg4: mp4v
aac: mp4a
amr_nb: samr
amr_wb: sawb
mov_text: tx3g
`)
	smoothTags = avformat.ParseTags(`
wmapro: 0x20616D77
ttml: dfxp
`)
	iPodTags = avformat.ParseTags(`
h264: avc1
mpeg4: mp4v
aac: mp4a
alac: alac
ac3: ac-3
mov_text: tx3g text
`)
	flashTags = avformat.ParseTags(`
mp3: .mp3
aac: mp4a
h264: avc1
vp6a: VP6A
vp6f: VP6F
`)
	avifTags = avformat.ParseTags("av1: av01\n")

	coverTags = avformat.ParseTags("mjpeg: 0xD\npng: 0xE\nbmp: 0x1B\n") // The types of a cover in the metadata.
)

// selectTag returns the code for a track. The result is zero if the format cannot contain the codec.
//
// Parameters:
//   - t: the track.
func (m *muxer) selectTag(t *outputTrack) uint32 {
	if t.isCover() {
		return firstTag(coverTags, t.format.ID)
	}
	if t.mode == modeIPod && !slices.ContainsFunc([]string{".m4a", ".m4v", ".m4b"}, func(extension string) bool {
		return strings.HasSuffix(strings.ToLower(m.out.Address), extension)
	}) {
		m.warn("Warning, extension is not .m4a nor .m4v Quicktime/Ipod might not play the file")
	}
	if t.mode == modeMOV {
		return m.quickTimeTag(t)
	}
	for _, table := range m.out.Format.Tags {
		for _, entry := range table {
			if entry.ID == t.format.ID && strings.EqualFold(tagText(entry.Tag), tagText(t.format.Tag)) {
				return entry.Tag
			}
		}
	}
	return 0
}

// firstTag returns the usual code of a codec, or zero.
//
// Parameters:
//   - table: the codes.
//   - id: the codec.
func firstTag(table []avformat.CodecTag, id avcodec.ID) uint32 {
	tag, _ := avformat.TagTables{table}.Tag(id)
	return tag
}

// quickTimeTag returns the code for a track of a QuickTime file. Some codecs have a different code for each picture
// format.
//
// Parameters:
//   - t: the track.
func (m *muxer) quickTimeTag(t *outputTrack) uint32 {
	id, tag := t.format.ID, t.format.Tag
	if tag == tagHint {
		tag = 0
	}
	depends := slices.Contains([]avcodec.ID{"dvvideo", avcodec.RawVideo, "h263", avcodec.H264, "dnxhd", "mpeg2video"}, id) ||
		id.BitsPerSample() != 0
	if tag != 0 && (m.out.Strict < avutil.ComplianceNormal || !depends) {
		return tag
	}
	switch id {
	case "dvvideo":
		return m.videoCassetteTag(t)
	case avcodec.RawVideo:
		return m.rawVideoTag(t)
	case "mpeg2video":
		return t.variantTag("m2v1", discTags)
	case avcodec.H264:
		if !t.format.Profile.Known() || t.format.Profile.Or(0)&intraProfile == 0 {
			return t.usualTag("avci")
		}
		if size := [2]int{t.format.Width, t.format.Height}; t.format.PixelFormat == avutil.PixelFormatYUV422P10LE &&
			(size == [2]int{4096, 2160} || size == [2]int{3840, 2160} || size == [2]int{2048, 1080}) {
			return avformat.MakeTag("aivx")
		}
		return t.variantTag("avci", intraTags)
	case "evc":
		return t.usualTag("evc1")
	case "apv":
		return t.usualTag("apv1")
	case "dnxhd":
		if t.format.Profile.Or(0) != 0 {
			return avformat.MakeTag("AVdh")
		}
		return avformat.MakeTag("AVdn")
	}
	switch t.format.Type {
	case avcodec.Video:
		if tag = firstTag(isom.VideoTags, id); tag == 0 {
			if tag = firstTag(riff.VideoTags, id); tag != 0 {
				m.warn("Using MS style video codec tag, the file may be unplayable!")
			}
		}
	case avcodec.Audio:
		if tag = firstTag(isom.AudioTags, id); tag == 0 {
			if code := firstTag(riff.AudioTags, id); code != 0 {
				tag = avformat.MakeTag("ms" + string([]byte{byte(code >> 8), byte(code)}))
				m.warn("Using MS style audio codec tag, the file may be unplayable!")
			}
		}
	case avcodec.Subtitle:
		tag = firstTag(isom.SubtitleTags, id)
	}
	return tag
}

// intraProfile is the flag of an H.264 profile that has only intra frames.
const intraProfile = 1 << 11

// usualTag returns the code that the track already has, or a different one if it has none.
//
// Parameters:
//   - usual: the different code.
func (t *outputTrack) usualTag(usual string) uint32 {
	if t.format.Tag != 0 {
		return t.format.Tag
	}
	return avformat.MakeTag(usual)
}

// tagVariant gives the codes for one format of the picture. Each code is for one frame rate.
type tagVariant struct {
	format        avutil.PixelFormat
	width, height int
	interlaced    bool
	tags          map[int]string
}

// discTags gives the codes of MPEG-2 for the XDCAM discs.
var discTags = []tagVariant{
	{avutil.PixelFormatYUV420P, 1280, 720, false, map[int]string{24: "xdv4", 25: "xdv5", 30: "xdv1", 50: "xdva", 60: "xdv9"}},
	{avutil.PixelFormatYUV420P, 1440, 1080, false, map[int]string{24: "xdv6", 25: "xdv7", 30: "xdv8"}},
	{avutil.PixelFormatYUV420P, 1440, 1080, true, map[int]string{25: "xdv3", 30: "xdv2"}},
	{avutil.PixelFormatYUV420P, 1920, 1080, false, map[int]string{24: "xdvd", 25: "xdve", 30: "xdvf"}},
	{avutil.PixelFormatYUV420P, 1920, 1080, true, map[int]string{25: "xdvc", 30: "xdvb"}},
	{avutil.PixelFormatYUV422P, 1280, 720, false, map[int]string{24: "xd54", 25: "xd55", 30: "xd51", 50: "xd5a", 60: "xd59"}},
	{avutil.PixelFormatYUV422P, 1920, 1080, false, map[int]string{24: "xd5d", 25: "xd5e", 30: "xd5f"}},
	{avutil.PixelFormatYUV422P, 1920, 1080, true, map[int]string{25: "xd5c", 30: "xd5b"}},
}

// intraTags gives the codes of H.264 with only intra frames.
var intraTags = []tagVariant{
	{
		avutil.PixelFormatYUV420P10LE, 960, 720, false,
		map[int]string{24: "ai5p", 25: "ai5q", 30: "ai5p", 50: "ai5q", 60: "ai5p"},
	},
	{avutil.PixelFormatYUV420P10LE, 1440, 1080, false, map[int]string{24: "ai53", 25: "ai52", 30: "ai53"}},
	{avutil.PixelFormatYUV420P10LE, 1440, 1080, true, map[int]string{50: "ai55", 60: "ai56"}},
	{
		avutil.PixelFormatYUV422P10LE, 1280, 720, false,
		map[int]string{24: "ai1p", 25: "ai1q", 30: "ai1p", 50: "ai1q", 60: "ai1p"},
	},
	{avutil.PixelFormatYUV422P10LE, 1920, 1080, false, map[int]string{24: "ai13", 25: "ai12", 30: "ai13"}},
	{avutil.PixelFormatYUV422P10LE, 1920, 1080, true, map[int]string{25: "ai15", 50: "ai15", 60: "ai16"}},
}

// variantTag returns the code for the format of the picture and the frame rate.
//
// Parameters:
//   - usual: the code if the table has no such format and the track has no code.
//   - variants: the table.
func (t *outputTrack) variantTag(usual string, variants []tagVariant) uint32 {
	f := t.format
	for _, v := range variants {
		if v.format == f.PixelFormat && v.width == f.Width && v.height == f.Height && v.interlaced == t.interlaced() {
			if tag, ok := v.tags[t.frameRate()]; ok {
				return avformat.MakeTag(tag)
			}
		}
	}
	return t.usualTag(usual)
}

// interlaced tells if the pictures have two fields.
func (t *outputTrack) interlaced() bool { return t.format.FieldOrder > avcodec.FieldProgressive }

// frameRate returns the mean frame rate without its fraction, or zero.
func (t *outputTrack) frameRate() int {
	if rate := t.stream.AverageRate; rate.Den != 0 {
		return rate.Num / rate.Den
	}
	return 0
}

// videoCassetteTag returns the code for a track with DV video.
//
// Parameters:
//   - t: the track.
func (m *muxer) videoCassetteTag(t *outputTrack) uint32 {
	// choose returns the first code if the condition is true.
	choose := func(condition bool, first, second string) uint32 {
		if condition {
			return avformat.MakeTag(first)
		}
		return avformat.MakeTag(second)
	}
	is422, units := t.format.PixelFormat == avutil.PixelFormatYUV422P, t.stream.TimeBase.Den
	switch {
	case t.format.Width == 720 && t.format.Height == 480:
		return choose(is422, "dv5n", "dvc ")
	case t.format.Width == 720 && is422:
		return avformat.MakeTag("dv5p")
	case t.format.Width == 720:
		return choose(t.format.PixelFormat == avutil.PixelFormatYUV420P, "dvcp", "dvpp")
	case t.format.Height == 720:
		return choose(units == 50, "dvhq", "dvhp")
	case t.format.Height == 1080:
		return choose(units == 25, "dvh5", "dvh6")
	}
	m.warn("unsupported height for dv codec")
	return 0
}

// rawFormat is the code and the number of bits for a pixel format.
type rawFormat struct {
	format avutil.PixelFormat
	tag    string
	bits   int
}

// rawFormats lists the pixel formats of raw video in QuickTime files.
var rawFormats = []rawFormat{
	{avutil.PixelFormatYUYV422, "yuv2", 0}, {avutil.PixelFormatYUYV422, "yuvs", 0}, {avutil.PixelFormatUYVY422, "2vuy", 0},
	{avutil.PixelFormatVYU444, "v308", 0}, {avutil.PixelFormatUYVA, "v408", 0}, {avutil.PixelFormatV30XLE, "v410", 0},
	{avutil.PixelFormatRGB555BE, "raw ", 16}, {avutil.PixelFormatRGB555LE, "L555", 16},
	{avutil.PixelFormatRGB565LE, "L565", 16}, {avutil.PixelFormatRGB565BE, "B565", 16},
	{avutil.PixelFormatGRAY16BE, "b16g", 16}, {avutil.PixelFormatRGB24, "raw ", 24}, {avutil.PixelFormatBGR24, "24BG", 24},
	{avutil.PixelFormatARGB, "raw ", 32}, {avutil.PixelFormatBGRA, "BGRA", 32}, {avutil.PixelFormatRGBA, "RGBA", 32},
	{avutil.PixelFormatABGR, "ABGR", 32}, {avutil.PixelFormatRGB48BE, "b48r", 48},
}

// readableRaw gives the pixel format of the code "raw " for each number of bits.
var readableRaw = map[int]avutil.PixelFormat{
	1: avutil.PixelFormatPAL8, 2: avutil.PixelFormatPAL8, 4: avutil.PixelFormatPAL8, 8: avutil.PixelFormatPAL8,
	16: avutil.PixelFormatRGB555BE, 24: avutil.PixelFormatRGB24, 32: avutil.PixelFormatARGB, 33: avutil.PixelFormatPAL8,
}

// rawVideoTag returns the code for a track with raw video. It also sets the number of bits.
//
// Parameters:
//   - t: the track.
func (m *muxer) rawVideoTag(t *outputTrack) uint32 {
	f := t.format
	tag := f.Tag
	for _, raw := range rawFormats {
		if raw.format == f.PixelFormat {
			tag = avformat.MakeTag(raw.tag)
			f.BitsPerCodedSample = raw.bits
			if f.Tag == tag {
				break
			}
		}
	}
	if tag == tagRaw && f.PixelFormat != readableRaw[f.BitsPerCodedSample] && f.PixelFormat != avutil.PixelFormatGRAY8 &&
		f.PixelFormat != avutil.PixelNone {
		m.warn("%s rawvideo cannot be written to mov, output file will be unreadable", f.PixelFormat)
	}
	return tag
}

// tagError makes the error for a codec that the format cannot contain.
//
// Parameters:
//   - s: the stream.
func tagError(s *avformat.Stream) error {
	return fmt.Errorf("could not find tag for codec %s in stream #%d, codec not currently supported in container",
		s.ID, s.Index)
}
