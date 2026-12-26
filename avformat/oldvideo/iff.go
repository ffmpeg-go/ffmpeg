// The IFF format of the Amiga and the DSDIFF format
// Copyright (c) 2008 Jaikrishnan Menon <realityman@gmx.net>
// Copyright (c) 2010 Peter Ross <pross@xvid.org>
// Copyright (c) 2010 Sebastian Vater <cdgs.basty@googlemail.com>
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

// Ported to Go from libavformat/iff.c in FFmpeg 9.1.

package oldvideo

import (
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	usual := hasForm("FORM", "8SVX", "16SV", "MAUD", "PBM ", "ACBM", "DEEP", "ILBM", "RGB8", "ANIM", "RGBN")
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "iff", LongName: "IFF (Interchange File Format)"},
		GenericIndex: true, NoByteSeek: true,
	}, func(start audiofile.Head) int {
		if start.Has(0, "FRM8") && start.Has(12, "DSD ") {
			return avformat.ProbeScoreMax
		}
		return usual(start)
	}, openIFF)
}

// iff reads IFF files. The file contains a picture, an animation, or audio.
type iff struct {
	*file
	isLong       bool   // The sizes have 64 bits.
	form         string // The type of the file.
	start, end   int64  // The positions of the data.
	size         uint32
	video, audio *avformat.Stream // Nil if there is no such stream.
	sound        int64            // The position of the audio in the last picture, or zero.
	resume       int64            // The position after the last picture.

	// These fields come from the headers.
	soundCompression byte // The compression in the 8SVX format.
	maudBits         uint16
	maudCompression  uint16
	screen           uint32 // The mode of the screen.
	picture          iffPicture
}

// iffPicture contains the fields for the decoder of the pictures.
type iffPicture struct {
	compression  byte
	transparency uint16
	masking      byte
	table        [32]byte // The table of the TVDC compression.
}

const iffUnknown = 0xFF // The value of a compression that is not in the file.

func openIFF(f *file) error {
	const animationStart = 12
	x := &iff{file: f, soundCompression: iffUnknown, maudBits: math.MaxUint16, maudCompression: math.MaxUint16}
	x.picture.compression = iffUnknown
	f.read = x.readPacket
	x.isLong = f.Tag() == "FRM8"
	x.readSize()
	if x.form = f.Tag(); x.form == "ANIM" {
		f.Skip(12) // The header of the first picture.
	}
	for !f.EOF() {
		mark, size, err := x.readChunk()
		if err != nil {
			return err
		}
		start := f.Tell()
		if err := x.readHeader(mark, size); err != nil {
			return err
		}
		f.Skip(start + size + size&1 - f.Tell())
	}
	isAnimation := x.form == "ANIM"
	if x.video == nil && (x.audio == nil || isAnimation) || x.video != nil && x.audio != nil && !isAnimation {
		return fmt.Errorf("the streams are not correct for the type %q: %w", x.form, avutil.ErrInvalidData)
	}
	if isAnimation {
		f.SeekTo(animationStart)
	} else {
		f.SeekTo(x.start)
	}
	if x.audio != nil {
		if err := x.finishAudio(); err != nil {
			return err
		}
	}
	if x.video != nil {
		x.finishVideo()
	}
	return nil
}

// readSize reads the size of a chunk.
func (x *iff) readSize() uint64 {
	if x.isLong {
		return x.Big64()
	}
	return uint64(x.Big32())
}

// readChunk reads the header of a chunk.
func (x *iff) readChunk() (mark string, size int64, err error) {
	mark = x.Tag()
	length := x.readSize()
	if length >= math.MaxInt64 {
		return "", 0, fmt.Errorf("the chunk %q has %d bytes: %w", mark, length, avutil.ErrInvalidData)
	}
	return mark, int64(length), nil
}

// iffRule tells what a chunk needs.
type iffRule struct {
	least      int64             // The smallest size.
	creates    avcodec.MediaType // The type of the stream that the chunk adds if there is none.
	needsVideo bool
	needsAudio bool
}

var iffRules = map[string]iffRule{
	"VHDR": {least: 14, creates: avcodec.Audio},
	"MHDR": {least: 32, creates: avcodec.Audio},
	"SXHD": {least: 22, creates: avcodec.Audio},
	"CHAN": {least: 4, needsAudio: true},
	"CAMG": {least: 4},
	"CMAP": {least: 3, needsVideo: true},
	"BMHD": {least: 9, creates: avcodec.Video},
	"DGBL": {least: 8, creates: avcodec.Video},
	"DLOC": {least: 4, creates: avcodec.Video},
	"DPAN": {needsVideo: true},
	"DPEL": {least: 4, needsVideo: true},
	"TVDC": {least: 32},
	"DIIN": {needsAudio: true},
	"PROP": {least: 4},
	"COMT": {least: 2, needsAudio: true},
}

// iffTexts contains the keys of the metadata for the chunks with text.
var iffTexts = map[string]string{"ANNO": "comment", "TEXT": "comment", "AUTH": "artist", "(c) ": "copyright", "NAME": "title"}

// iffFormats contains the pixel formats of DEEP pictures. The keys are the types of the four components.
var iffFormats = map[string]avutil.PixelFormat{
	"\x00\x00\x00\x03\x00\x01\x00\x08\x00\x02\x00\x08\x00\x03\x00\x08": avutil.PixelFormatRGB24,
	"\x00\x00\x00\x04\x00\x01\x00\x08\x00\x02\x00\x08\x00\x03\x00\x08": avutil.PixelFormatRGBA,
	"\x00\x00\x00\x04\x00\x03\x00\x08\x00\x02\x00\x08\x00\x01\x00\x08": avutil.PixelFormatBGRA,
	"\x00\x00\x00\x04\x00\x11\x00\x08\x00\x01\x00\x08\x00\x02\x00\x08": avutil.PixelFormatARGB,
	"\x00\x00\x00\x04\x00\x11\x00\x08\x00\x03\x00\x08\x00\x02\x00\x08": avutil.PixelFormatABGR,
}

// stream returns the stream of a type. It adds the stream if there is none.
//
// Parameters:
//   - s: the field with the stream.
//   - kind: the type.
func (x *iff) stream(s **avformat.Stream, kind avcodec.MediaType) {
	if *s == nil {
		*s = x.in.AddStream(avcodec.Parameters{Type: kind}, avutil.Rational{Num: 1, Den: 90000})
	}
}

// readHeader reads a chunk before the data.
//
// Parameters:
//   - mark: the type of the chunk.
//   - size: the number of bytes in it.
func (x *iff) readHeader(mark string, size int64) error {
	if key := iffTexts[mark]; key != "" {
		return x.readText(x.in.Metadata.Set, key, uint32(size))
	}
	rule := iffRules[mark]
	if size < rule.least || rule.needsVideo && x.video == nil || rule.needsAudio && x.audio == nil {
		return fmt.Errorf("the chunk %q with %d bytes is not correct: %w", mark, size, avutil.ErrInvalidData)
	}
	switch rule.creates {
	case avcodec.Audio:
		x.stream(&x.audio, avcodec.Audio)
	case avcodec.Video:
		x.stream(&x.video, avcodec.Video)
	}
	switch mark {
	case "VHDR", "MHDR", "SXHD", "CHAN":
		return x.readSoundHeader(mark, size)
	case "CAMG":
		x.screen = x.Big32()
	case "CMAP", "BMHD", "DGBL", "DLOC", "DPAN", "DPEL", "TVDC":
		return x.readPictureHeader(mark, size)
	case "ABIT", "BODY", "DBOD", "DSD ", "DST ", "MDAT":
		if x.start = x.Tell(); x.start > math.MaxInt64-size {
			return fmt.Errorf("the data has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		x.end, x.size = x.start+size, uint32(size)
		if mark == "DST " {
			return x.readFrame(nil)
		}
	case "FVER":
		if x.form == "DSD " || x.form == "DST " {
			if size < 4 {
				return fmt.Errorf("the version has %d bytes: %w", size, avutil.ErrInvalidData)
			}
			x.stream(&x.audio, avcodec.Audio)
		}
	case "DIIN":
		return x.readChunks(x.Tell()+size, x.readEdit)
	case "PROP":
		end := x.Tell() + size
		if kind := x.Tag(); kind != "SND " {
			x.in.Warn(fmt.Sprintf("unknown property type %q", kind))
			return nil
		}
		if x.audio == nil {
			return fmt.Errorf("the file has no version: %w", avutil.ErrInvalidData)
		}
		return x.readChunks(end, x.readProperty)
	case "COMT":
		return x.readComments()
	}
	return nil
}

// readSoundHeader reads a chunk with the format of the audio.
//
// Parameters: refer to readHeader.
func (x *iff) readSoundHeader(mark string, size int64) error {
	const least, stereo = 16, 6
	s := x.audio
	switch mark {
	case "VHDR":
		x.Skip(12)
		s.SampleRate, s.Layout = int(x.Big16()), avutil.DefaultLayout(1)
		if size >= least {
			x.Skip(1)
			x.soundCompression = x.Byte()
		}
	case "CHAN":
		if s.Layout = avutil.DefaultLayout(1); int32(x.Big32()) >= stereo {
			s.Layout = avutil.DefaultLayout(2)
		}
	case "MHDR":
		x.Skip(4)
		x.maudBits = x.Big16()
		x.Skip(2)
		num, den := x.Big32(), uint32(x.Big16())
		if den == 0 {
			return fmt.Errorf("the sample rate is not correct: %w", avutil.ErrInvalidData)
		}
		x.Skip(2)
		s.SampleRate = int(int32(num / den))
		channels := int(x.Big16())
		x.maudCompression = x.Big16()
		return setIFFLayout(s, channels)
	case "SXHD":
		if bits := x.Byte(); bits != 8 {
			return fmt.Errorf("the samples have %d bits: %w", bits, avutil.ErrInvalidData)
		}
		s.ID = "pcm_s8_planar"
		x.Skip(9)
		if compression := x.Big32(); compression != 0 {
			return fmt.Errorf("the compression %d is not supported: %w", compression, avutil.ErrInvalidData)
		}
		x.Skip(1)
		if err := setIFFLayout(s, int(x.Byte())); err != nil {
			return err
		}
		s.SampleRate = int(int32(x.Big32()))
		s.SetTimeBase(64, 1, int64(s.SampleRate))
	}
	return nil
}

// setIFFLayout sets the channels of the audio. The order of the channels is known only for mono and stereo.
//
// Parameters:
//   - s: the stream.
//   - channels: the number of channels.
func setIFFLayout(s *avformat.Stream, channels int) error {
	if channels == 0 {
		return fmt.Errorf("the audio has no channels: %w", avutil.ErrInvalidData)
	}
	if s.Layout = (avutil.ChannelLayout{Channels: channels}); channels <= 2 {
		s.Layout = avutil.DefaultLayout(channels)
	}
	return nil
}

const iffExtradata = 41 // The number of bytes before the palette in the extradata.

// readPictureHeader reads a chunk with the format of the pictures.
//
// Parameters: refer to readHeader.
func (x *iff) readPictureHeader(mark string, size int64) error {
	const mostPalette = 768
	s, picture := x.video, &x.picture
	switch mark {
	case "CMAP":
		if size > mostPalette || size%3 != 0 {
			return fmt.Errorf("the palette has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		palette, err := x.exact(size)
		if err != nil {
			return err
		}
		s.Extradata = append(make([]byte, iffExtradata), palette...)
	case "BMHD":
		s.Width, s.Height = int(x.Big16()), int(x.Big16())
		x.Skip(4)
		s.BitsPerCodedSample = int(x.Byte())
		if size >= 10 {
			picture.masking = x.Byte()
		}
		if size >= 11 {
			picture.compression = x.Byte()
		}
		if size >= 14 {
			x.Skip(1)
			picture.transparency = x.Big16()
		}
		if size >= 16 {
			s.Aspect = avutil.Rational{Num: int(x.Byte()), Den: int(x.Byte())}
		}
	case "DGBL":
		s.Width, s.Height, picture.compression = int(x.Big16()), int(x.Big16()), byte(x.Big16())
		s.Aspect = avutil.Rational{Num: int(x.Byte()), Den: int(x.Byte())}
		s.BitsPerCodedSample = 24
	case "DLOC":
		s.Width, s.Height = int(x.Big16()), int(x.Big16())
	case "DPAN":
		x.Skip(2)
		s.Duration = int64(x.Big16())
	case "DPEL":
		if size&3 != 0 {
			return fmt.Errorf("the color format has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		components, err := x.exact(16)
		if err != nil {
			return err
		}
		format, known := iffFormats[string(components)]
		if !known {
			return fmt.Errorf("the color format %x is not supported: %w", components, avutil.ErrUnsupported)
		}
		s.PixelFormat = format
	case "TVDC":
		x.Read(picture.table[:])
	}
	return nil
}

// readText adds a text to metadata.
//
// Parameters:
//   - set: adds an entry to the metadata.
//   - key: the key of the entry.
//   - size: the number of bytes.
func (x *iff) readText(set func(key, value string), key string, size uint32) error {
	text, err := x.exact(int64(size))
	if err != nil {
		return err
	}
	set(key, cString(text))
	return nil
}

// readChunks reads the chunks in a chunk of a DSDIFF file.
//
// Parameters:
//   - end: the position after the last chunk.
//   - read: reads the contents of a chunk.
func (x *iff) readChunks(end int64, read func(mark string, size int64) error) error {
	const header = 12
	for x.Tell()+header <= end && !x.EOF() {
		mark, length := x.Tag(), x.Big64()
		if length >= math.MaxInt64 {
			return fmt.Errorf("the chunk %q has %d bytes: %w", mark, length, avutil.ErrInvalidData)
		}
		start, size := x.Tell(), int64(length)
		if err := read(mark, size); err != nil {
			return err
		}
		x.Skip(start + size + size&1 - x.Tell())
	}
	return nil
}

// readEdit reads the artist and the title of a DSDIFF file.
//
// Parameters: refer to readHeader.
func (x *iff) readEdit(mark string, size int64) error {
	key := map[string]string{"DIAR": "artist", "DITI": "title"}[mark]
	if key == "" || size <= 4 {
		return nil
	}
	return x.readText(x.in.Metadata.Set, key, uint32(min(int64(x.Big32()), size-4)))
}

// iffLayouts contains the layouts for the lists of channels in DSDIFF files.
var iffLayouts = map[string]string{
	"SLFTSRGT":                 "stereo",
	"MLFTMRGTC   LS  RS  ":     "5.0(side)",
	"MLFTMRGTC   LFE LS  RS  ": "5.1(side)",
}

// readProperty reads a chunk with the format of the audio in a DSDIFF file.
//
// Parameters: refer to readHeader.
func (x *iff) readProperty(mark string, size int64) error {
	const mostChannels = 6
	s := x.audio
	if least := map[string]int64{"ABSS": 8, "CHNL": 2, "CMPR": 4, "FS  ": 4, "LSCO": 2}[mark]; size < least {
		return fmt.Errorf("the chunk %q has %d bytes: %w", mark, size, avutil.ErrInvalidData)
	}
	switch mark {
	case "ABSS":
		hours, minutes, seconds, samples := x.Big16(), x.Byte(), x.Byte(), int32(x.Big32())
		s.Metadata.Set("absolute_start_time", cut23(fmt.Sprintf("%02dh:%02dm:%02ds:%d", hours, minutes, seconds, samples)))
	case "CHNL":
		channels := int(x.Big16())
		if s.Layout = (avutil.ChannelLayout{Channels: channels}); channels == 0 || size < int64(2+4*channels) {
			return fmt.Errorf("the audio has %d channels: %w", channels, avutil.ErrInvalidData)
		}
		if channels > mostChannels {
			x.in.Warn(fmt.Sprintf("the order of %d channels is not known", channels))
			return nil
		}
		names := make([]byte, 4*channels)
		x.Read(names)
		if layout := iffLayouts[string(names)]; layout != "" {
			s.Layout, _ = avutil.ParseLayout(layout)
		}
	case "CMPR":
		compression := x.Tag()
		s.Tag = little.Uint32([]byte(compression))
		if s.ID = (map[string]avcodec.ID{"DSD ": "dsd_msbf", "DST ": "dst"}[compression]); s.ID == "" {
			return fmt.Errorf("the compression %q is not supported: %w", compression, avutil.ErrUnsupported)
		}
	case "FS  ":
		s.SampleRate = int(x.Big32() / 8)
	case "ID3 ":
		start := x.Tell()
		if size >= id3.HeaderSize {
			tag := id3.Read(x.in, "ID3")
			x.in.Metadata.AddAll(&tag.Metadata)
			tag.Privates = nil // As in FFmpeg, ignore them.
			tag.Apply(x.in)
		}
		if x.Tell()-start > size {
			return fmt.Errorf("an ID3 tag is larger than its chunk: %w", avutil.ErrInvalidData)
		}
	case "LSCO":
		const unknown = 0xFFFF
		speakers := x.Big16()
		if speakers == unknown {
			return nil
		}
		if layout := map[uint16]string{0: "stereo", 3: "5.0(side)", 4: "5.1(side)"}[speakers]; layout != "" {
			s.Layout, _ = avutil.ParseLayout(layout)
		} else if speakers < 3 || s.Layout.Channels == 0 {
			return fmt.Errorf("the loudspeaker configuration %d is not supported: %w", speakers, avutil.ErrUnsupported)
		}
	}
	return nil
}

// cut23 cuts a text after 23 characters, which is the size of the memory for it in FFmpeg.
//
// Parameters:
//   - text: the text.
func cut23(text string) string { return text[:min(len(text), 23)] }

// readComments reads the comments of a DSDIFF file.
func (x *iff) readComments() error {
	const channel, source, history = 1, 2, 3
	name := func(names []string, i uint16, other string) string {
		if int(i) < len(names) {
			return names[i]
		}
		return other
	}
	for i := range x.Big16() {
		x.audio.Metadata.Set("comment_time", cut23(fmt.Sprintf("%04d-%02d-%02d %02d:%02d",
			x.Big16(), x.Byte(), x.Byte(), x.Byte(), x.Byte())))
		kind, number := x.Big16(), x.Big16()
		key := "comment"
		switch kind {
		case channel:
			if key = "channel_comment"; i > 0 {
				key = fmt.Sprintf("channel%d_comment", number)
			}
		case source:
			key = name([]string{"dsd_source_comment", "analogue_source_comment", "pcm_source_comment"}, number, "source_comment")
		case history:
			key = name(strings.Fields("general_remark operator_name creating_machine timezone file_revision"), number, "file_history")
		}
		size := x.Big32()
		if err := x.readText(x.in.Metadata.Set, key, size); err != nil {
			return err
		}
		x.Skip(int64(size & 1))
	}
	return nil
}

// finishAudio sets the codec of the audio stream after the headers.
func (x *iff) finishAudio() error {
	s := x.audio
	s.SetTimeBase(32, 1, int64(s.SampleRate))
	switch {
	case s.ID != avcodec.None:
	case x.form == "16SV":
		s.ID = "pcm_s16be_planar"
	case x.form == "MAUD":
		s.ID = map[[2]uint16]avcodec.ID{{8, 0}: pcm8, {16, 0}: "pcm_s16be", {8, 2}: "pcm_alaw", {8, 3}: "pcm_mulaw"}[[2]uint16{x.maudBits, x.maudCompression}]
	default:
		s.ID = map[byte]avcodec.ID{0: "pcm_s8_planar", 1: "8svx_fib", 2: "8svx_exp"}[x.soundCompression]
	}
	if s.ID == "" {
		return fmt.Errorf("the compression of the audio is not supported: %w", avutil.ErrUnsupported)
	}
	s.BitsPerCodedSample = s.ID.BitsPerSample()
	s.BlockAlign = s.Layout.Channels * s.BitsPerCodedSample
	s.BitRate = int64(s.BlockAlign) * int64(s.SampleRate)
	if x.hasBlocks() && s.BlockAlign <= 0 {
		return fmt.Errorf("the size of a block is not known: %w", avutil.ErrInvalidData)
	}
	return nil
}

// hasBlocks tells if the program can divide the audio into small packets. Other audio is one packet.
func (x *iff) hasBlocks() bool { return x.form == "MAUD" || x.audio.ID == "dsd_msbf" }

// finishVideo writes the header for the decoder after all chunks are known.
func (x *iff) finishVideo() {
	const holdAndModify, extraHalfBrite, mostBits = 0x800, 0x80, 8
	s, picture := x.video, x.picture
	if x.form == "ANIM" {
		s.SetTimeBase(32, 1, 60)
	}
	bits := s.BitsPerCodedSample
	hold, flags := byte(0), byte(0)
	if x.screen&holdAndModify != 0 && bits <= mostBits {
		if hold = 4; bits > 6 {
			hold = 6
		}
		s.BitsPerCodedSample = 24
	}
	if x.screen&extraHalfBrite != 0 && bits <= mostBits {
		flags = 1
	}
	if s.Extradata == nil {
		s.Extradata = make([]byte, iffExtradata)
	}
	header := []byte{0, iffExtradata, picture.compression, byte(bits), hold, flags}
	header = append(big.AppendUint16(header, picture.transparency), picture.masking)
	copy(s.Extradata, append(header, picture.table[:]...))
	s.ID, s.Tag = "iff_ilbm", little.Uint32([]byte(x.form))
}

func (x *iff) readPacket(p *avcodec.Packet) error {
	const blocks = 1024
	position := x.Tell()
	switch {
	case x.EOF() || x.form != "ANIM" && position >= x.end:
		return io.EOF
	case x.sound != 0:
		x.SeekTo(x.sound)
		size := int(x.readSize())
		err := x.ReadPacket(p, size)
		p.Stream, p.Duration = x.audio.Index, int64(size/x.audio.Layout.Channels)
		p.Position, x.sound = math.MaxInt32, 0
		x.SeekTo(x.resume)
		return err
	case x.form == "ANIM":
		return x.readPicture(p)
	case x.audio != nil && x.audio.ID == "dst":
		return x.readFrame(p)
	case x.audio != nil && x.hasBlocks():
		return x.ReadPacket(p, int(min(x.end-position, int64(blocks*x.audio.BlockAlign))))
	case x.size == 0 || x.size > math.MaxInt32:
		return fmt.Errorf("the data has %d bytes: %w", x.size, avutil.ErrInvalidData)
	}
	err := x.ReadPacket(p, int(x.size))
	p.Key = x.video != nil && position == x.start
	return err
}

// readPicture reads a picture of an animation. The picture is a complete ILBM file without its header.
//
// Parameters:
//   - p: receives the packet.
func (x *iff) readPicture(p *avcodec.Packet) error {
	const first, header = 12, 8
	isFirst := x.Tell() == first
	start, size := int64(0), int64(0)
	for !x.EOF() {
		start = x.Tell()
		mark := x.Tag()
		size = int64(x.Big32())
		form := x.Tag()
		if mark == "FORM" && form == "ILBM" {
			x.Skip(-4)
			break
		}
		if mark != "FORM" || form != "ANIM" {
			x.Skip(size)
		}
	}
	if x.EOF() {
		return io.EOF
	}
	if size == 0 || size > math.MaxInt32 {
		return fmt.Errorf("a picture has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	if err := x.ReadPacket(p, int(size)); err != nil {
		return err
	}
	p.Stream, p.Position, p.Key, p.Duration = x.video.Index, start, isFirst, 10
	const durationAt, leastTimes = 14, 40
	if at := findIFFChunk(p.Data, "ANHD"); at > 0 && big.Uint32(p.Data[at-4:]) >= leastTimes {
		p.Duration = 0
		if at += durationAt; at+4 <= len(p.Data) {
			p.Duration = int64(big.Uint32(p.Data[at:]))
		}
	}
	if x.audio != nil {
		if at := findIFFChunk(p.Data, "SBDY"); at > 0 {
			x.sound, x.resume = start+header+int64(at)-4, x.Tell()
		}
	}
	return nil
}

// findIFFChunk returns the position of the contents of a chunk in a picture, or zero.
//
// Parameters:
//   - picture: the picture.
//   - mark: the type of the chunk.
func findIFFChunk(picture []byte, mark string) int {
	// As in FFmpeg, the program does not use the sizes of the chunks. It examines each eighth position.
	for i := 4; i+8 < len(picture); i += 8 {
		if string(picture[i:i+4]) == mark {
			return i + 8
		}
	}
	return 0
}

// readFrame reads a frame with the DST compression.
//
// Parameters:
//   - p: receives the packet. If it is nil, the function only finds the first frame.
func (x *iff) readFrame(p *avcodec.Packet) error {
	const framesPerSecond = 75
	if len(x.in.Streams) == 0 {
		return fmt.Errorf("the file has no audio stream: %w", avutil.ErrInvalidData)
	}
	s := x.in.Streams[0]
	for !x.EOF() {
		position := x.Tell()
		if position >= x.end {
			break
		}
		mark, size, err := x.readChunk()
		if err != nil || size == 0 {
			return fmt.Errorf("the chunk %q has %d bytes: %w", mark, size, avutil.ErrInvalidData)
		}
		start := x.Tell()
		switch mark {
		case "DSTF":
			if p == nil {
				x.start, x.size = position, uint32(x.end-position)
				return nil
			}
			if err := x.ReadPacket(p, int(size)); err != nil {
				return err
			}
			x.Skip(size & 1)
			p.Stream, p.Key, p.Position, p.Duration = x.audio.Index, true, position, int64(s.SampleRate/framesPerSecond)
			return nil
		case "FRTE":
			if size < 4 {
				return fmt.Errorf("the number of frames is missing: %w", avutil.ErrInvalidData)
			}
			s.Duration = int64(uint64(x.Big32()) * uint64(s.SampleRate) / framesPerSecond)
		}
		x.Skip(start + size + size&1 - x.Tell())
	}
	return io.EOF
}
