// NUT
// Copyright (c) 2004-2007 Michael Niedermayer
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

// Ported to Go from libavformat/nut.c and libavformat/nut.h in FFmpeg 9.1.

// Package nut contains the demuxer and the muxer for NUT files.
//
// A NUT file has headers and frames. A header starts with a code of 8 bytes and ends with a checksum. A frame starts with one
// byte, which selects a row in a table of the main header. The row gives the properties that the frame has in common with
// many other frames, so the header of most frames has only 2 or 3 bytes. A synchronization point comes before some key
// frames. It gives the time, and the position from which all streams have a key frame.
package nut

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
)

// These codes come before the headers. The first letter is always N.
const (
	mainCode   = 0x4E4D7A561F5F04AD
	streamCode = 0x4E5311405BF2F9DB
	syncCode   = 0x4E4BE4ADEECA4569
	indexCode  = 0x4E58DD672F23E64E
	infoCode   = 0x4E49AB68B596BA78
)

const (
	marker      = "nut/multimedia container\x00" // The start of a file.
	largeHeader = 4096                           // The length of a larger header has a checksum of its own.
)

// These are the versions of the format.
const (
	minVersion    = 2
	stableVersion = 3 // Version 4 has flags in the main header and additional data in the frames.
	maxVersion    = 4
)

// These are the properties of a frame.
const (
	flagKey       = 1 << 0
	flagCodedTime = 1 << 3  // The header of the frame has the time.
	flagStream    = 1 << 4  // The header has the number of the stream.
	flagSize      = 1 << 5  // The header has the high part of the size.
	flagChecksum  = 1 << 6  // The header has a checksum.
	flagReserved  = 1 << 7  // The header has values that this version does not know.
	flagSideData  = 1 << 8  // Side data and metadata come before the data.
	flagPrefix    = 1 << 10 // The header has the number of the prefix.
	flagMatchTime = 1 << 11
	flagCoded     = 1 << 12 // The header changes the flags of the row.
	flagInvalid   = 1 << 13 // The row is not in use.
)

// syncMode is a set of properties of the synchronization points.
type syncMode int

const (
	syncTimestamped syncMode = 1 // The points have the date.
	syncNone        syncMode = 2 // Only the first point is there. It is not possible to find a time.
)

// frameCode is a row of the table for the first byte of a frame.
type frameCode struct {
	flags    uint16
	stream   int
	multiple uint16 // The high part of the size is multiplied by this number.
	low      uint16 // The low part of the size.
	delta    int16  // The time after the previous frame of the stream.
	reserved uint8
	prefix   uint8 // The number of the bytes that are at the start of the frame, but not in the file.
}

// streamState is the part of a stream that the demuxer and the muxer have in common.
type streamState struct {
	base        int   // The position of the time base in the list of the file.
	shift       int   // The number of bits in a short time.
	maxDistance int64 // A frame needs a checksum if the time after the previous frame is longer.

	lastPTS   int64
	lastFlags int
}

// fullTime returns the time that is the nearest to the previous one and has given low bits.
//
// Parameters:
//   - low: the low bits.
func (s *streamState) fullTime(low int64) int64 {
	mask := int64(1)<<s.shift - 1
	start := s.lastPTS - mask/2
	return (low-start)&mask + start
}

// syncPoint is a synchronization point.
type syncPoint struct {
	position int64
	back     int64 // All streams have a key frame between this position and the synchronization point.
	time     int64 // In microseconds.
}

// container is the part that the demuxer and the muxer have in common.
type container struct {
	version     int
	mode        syncMode
	maxDistance int64 // The largest distance between two synchronization points in bytes.
	bases       []avutil.Rational
	codes       [256]frameCode
	prefixes    [][]byte // The first one is empty.
	states      []streamState
	lastSync    int64 // The position of the last synchronization point.
}

// resetTimes sets the previous times of all streams.
//
// Parameters:
//   - base: the time base.
//   - time: the time.
func (c *container) resetTimes(base avutil.Rational, time int64) {
	for i := range c.states {
		s := &c.states[i]
		to := c.bases[s.base]
		s.lastPTS = avutil.Rescale(time, int64(base.Num)*int64(to.Den), int64(base.Den)*int64(to.Num), avutil.RoundDown)
	}
}

// checksum continues the calculation of a checksum. The result is zero after the checksum itself.
//
// Parameters:
//   - value: the checksum of the data before, or zero.
//   - data: the data.
func checksum(value uint32, data []byte) uint32 { return crc.IEEE32.Update(value, data) }

// dispositions lists the dispositions that a file can have.
var dispositions = avformat.DispositionNames[:6]

// metadataNames gives the names of the tags in a file.
var metadataNames = []avutil.TagName{
	{Native: "Author", Generic: "artist"},
	{Native: "X-CreationTime", Generic: "date"},
	{Native: "CreationTime", Generic: "date"},
	{Native: "SourceFilename", Generic: "filename"},
	{Native: "X-Language", Generic: "language"},
	{Native: "X-Disposition", Generic: "disposition"},
	{Native: "X-Replaces", Generic: "replaces"},
	{Native: "X-Depends", Generic: "depends"},
	{Native: "X-Uses", Generic: "uses"},
	{Native: "X-UsesFont", Generic: "usesfont"},
}

// streamTypes lists the types of the streams. The position is the number in the file.
var streamTypes = [...]avcodec.MediaType{avcodec.Video, avcodec.Audio, avcodec.Subtitle, avcodec.Data}

// These tables list the codes of the codecs that are special for NUT.
var (
	subtitleTags = avformat.ParseTags(`
text: UTF8
ass: 0x00415353 0x00535341
dvd_subtitle: DVDS
dvb_subtitle: DVBS
dvb_teletext: DVBT`[1:])

	dataTags = avformat.ParseTags(`
text: UTF8`[1:])

	videoTags = avformat.ParseTags(`
gif: 0x00464947
xface: XFAC
vp9: VP90
hevc: HEVC
cpia: CPiA
rawvideo: 0x0F424752 0x0F524742 0x10424752 0x10524742 0x5247420F 0x4247520F 0x52474210 0x42475210 0x0C424752 0x0C524742
rawvideo: 0x5247420C 0x4247520C RGBA 0x00424752 BGRA 0x00524742 ABGR 0x52474200 ARGB 0x42475200 0x18424752 0x18524742
rawvideo: 411P 422P 440P 444P B1W0 B0W1 0x08524742 0x08424752 0x04524742 0x04424752 B4BY R4BY BGR0 RGB0 0BGR 0RGB
rawvideo: RBA@ BRA@ @RBA @BRA 0x090B3359 0x59330B09 0x090A3359 0x59330A09 0x09003359 0x59330009 0x0A0B3359 0x59330B0A
rawvideo: 0x0A0A3359 0x59330A0A 0x0A003359 0x5933000A 0x0C0B3359 0x59330B0C 0x0C0A3359 0x59330A0C 0x0C003359 0x5933000C
rawvideo: 0x0E0B3359 0x59330B0E 0x0E0A3359 0x59330A0E 0x0E003359 0x5933000E 0x10003159 0x59310010 0x100B3359 0x59330B10
rawvideo: 0x100A3359 0x59330A10 0x10003359 0x59330010 0x080B3459 0x080A3459 0x08003459 0x08003259 0x09003159 0x59310009
rawvideo: 0x090B3459 0x59340B09 0x090A3459 0x59340A09 0x09003459 0x59340009 0x0A003159 0x5931000A 0x0A0B3459 0x59340B0A
rawvideo: 0x0A0A3459 0x59340A0A 0x0A003459 0x5934000A 0x0C003459 0x5934000C 0x0C0A3459 0x59340A0C 0x0C003159 0x5931000C
rawvideo: 0x10003159 0x59310010 0x100B3459 0x59340B10 0x100A3459 0x59340A10 0x10003459 0x59340010 0x0E003159 0x5931000E
rawvideo: 0x08003347 0x09003347 0x47330009 0x0A003347 0x4733000A 0x0C003347 0x4733000C 0x0E003347 0x4733000E 0x10003347
rawvideo: 0x47330010 0x11003347 0x47330011 0x21003347 0x47330021 0x08003447 0x0A003447 0x4734000A 0x0C003447 0x4734000C
rawvideo: 0x0E003447 0x4734000E 0x10003447 0x47340010 0x11003447 0x47340011 0x21003447 0x47340021 XYZ$ $ZYX 0x084C4150
rawvideo: 0x084742BA 0x104742BA 0xBA424710 0x084752BA 0x104752BA 0xBA524710 0x084247BA 0x104247BA 0xBA474210 0x085247BA
rawvideo: 0x105247BA 0xBA475210`[1:])

	audioTags = avformat.ParseTags(`
pcm_f32be: 0x50464420
pcm_f32le: 0x20444650
pcm_f64be: @DFP
pcm_f64le: PFD@
pcm_s16be: 0x50534410
pcm_s16le: 0x10445350
pcm_s24be: 0x50534418
pcm_s24le: 0x18445350
pcm_s32be: 0x50534420
pcm_s32le: 0x20445350
pcm_s64be: @DSP
pcm_s64le: PSD@
pcm_s8: 0x08445350
pcm_u16be: 0x50554410
pcm_u16le: 0x10445550
pcm_u24be: 0x50554418
pcm_u24le: 0x18445550
pcm_u32be: 0x50554420
pcm_u32le: 0x20445550
pcm_u8: 0x08445550
pcm_s8_planar: 0x08505350
pcm_s16be_planar: 0x50535010
pcm_s16le_planar: 0x10505350
pcm_s24le_planar: 0x18505350
pcm_s32le_planar: 0x20505350`[1:])

	otherAudioTags = avformat.ParseTags(`
comfortnoise: 3389
pcm_alaw: ALAW
pcm_mulaw: ULAW
mp3: 0x2033504D
opus: Opus
wavpack: wvpk`[1:])
)

// tags lists all codes that the muxer can write. The first code of a codec has priority.
var tags = avformat.TagTables{videoTags, audioTags, subtitleTags, riff.VideoTags, riff.AudioTags, otherAudioTags, dataTags}
