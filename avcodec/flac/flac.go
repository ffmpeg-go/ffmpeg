// FLAC common code
// Copyright (c) 2003 Alex Beregszaszi
// Copyright (c) 2009 Justin Ruggles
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

// Ported to Go from libavcodec/flac.c, libavcodec/flac.h and libavcodec/flacdata.c in FFmpeg 9.1.

// Package flac contains the decoder, the encoder and the parser for FLAC audio.
package flac

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// ID is the codec.
const ID avcodec.ID = "flac"

const longName = "FLAC (Free Lossless Audio Codec)"

// These are the limits of the format.
const (
	StreamInfoSize = 34 // The number of bytes in a STREAMINFO block.
	maxChannels    = 8
	minBlockSize   = 16
	maxBlockSize   = 65535
	minFrameSize   = 10
)

// Marker is at the start of a file.
const Marker = "fLaC"

// BlockType is the type of a metadata block.
type BlockType int

// These are the values of [BlockType].
const (
	BlockStreamInfo BlockType = iota
	BlockPadding
	BlockApplication
	BlockSeekTable
	BlockVorbisComment
	BlockCueSheet
	BlockPicture
)

// stereoMode is the relation between the two channels in a frame and the channels of the audio.
type stereoMode int

// These are the values of [stereoMode].
const (
	independent stereoMode = iota
	leftSide               // The second channel is the difference.
	rightSide              // The first channel is the difference.
	midSide                // The first channel is the mean, and the second channel is the difference.
)

// sampleRates and blockSizes give the meaning of the codes in a frame header. Zero is for codes with a different meaning.
var (
	sampleRates = [16]int{0, 88200, 176400, 192000, 8000, 16000, 22050, 24000, 32000, 44100, 48000, 96000}
	blockSizes  = [16]int{0, 192, 576, 1152, 2304, 4608, 0, 0, 256, 512, 1024, 2048, 4096, 8192, 16384, 32768}
	sampleSizes = [8]int{0, 8, 12, 0, 16, 20, 24, 32}
)

// layouts contains the layout for each number of channels.
var layouts = [maxChannels]avutil.ChannelLayout{
	layout("mono"), layout("stereo"), layout("3.0"), layout("quad"),
	layout("5.0(side)"), layout("5.1(side)"), layout("6.1"), layout("7.1"),
}

// layout returns the layout with a name.
//
// Parameters:
//   - name: the name. It must be correct.
func layout(name string) avutil.ChannelLayout {
	l, err := avutil.ParseLayout(name)
	if err != nil {
		panic(err)
	}
	return l
}

// UsualLayout tells if a layout is the one that a decoder uses for its number of channels.
//
// Parameters:
//   - l: the layout.
func UsualLayout(l avutil.ChannelLayout) bool {
	return l.Channels >= 1 && l.Channels <= maxChannels && l == layouts[l.Channels-1]
}

// setLayout sets the layout of a stream if its number of channels is different or if it has no layout.
//
// Parameters:
//   - stream: the format of the stream.
//   - channels: the number of channels.
func setLayout(stream *avcodec.Parameters, channels int) {
	if stream.Layout.Channels != channels || stream.Layout.Mask == 0 {
		stream.Layout = layouts[channels-1]
	}
}

// StreamInfo is the contents of a STREAMINFO block. A number is zero if it is not known.
type StreamInfo struct {
	MaxBlockSize int
	SampleRate   int
	Channels     int
	BitsPerRaw   int
	Samples      int64
}

// ParseStreamInfo reads a STREAMINFO block.
//
// Parameters:
//   - data: the contents of the block, without its header.
func ParseStreamInfo(data []byte) (StreamInfo, error) {
	if len(data) < StreamInfoSize {
		return StreamInfo{}, fmt.Errorf("STREAMINFO has %d bytes: %w", len(data), avutil.ErrInvalidData)
	}
	r := bitio.NewReader(data)
	r.Skip(16) // The smallest block.
	info := StreamInfo{MaxBlockSize: int(r.Bits(16))}
	r.Skip(24 + 24) // The smallest and the largest frame.
	info.SampleRate = int(r.Bits(20))
	info.Channels = int(r.Bits(3)) + 1
	info.BitsPerRaw = int(r.Bits(5)) + 1
	info.Samples = int64(r.Bits64(36))
	if info.MaxBlockSize < minBlockSize {
		return info, fmt.Errorf("largest block is %d: %w", info.MaxBlockSize, avutil.ErrInvalidData)
	}
	if info.BitsPerRaw < 4 {
		return info, fmt.Errorf("%d bits in each sample: %w", info.BitsPerRaw, avutil.ErrInvalidData)
	}
	return info, nil
}

// FindStreamInfo returns the STREAMINFO block in the extradata of a stream. The result is nil if there is none.
//
// Parameters:
//   - extradata: the block, or the start of a file.
func FindStreamInfo(extradata []byte) []byte {
	if len(extradata) >= 4 && string(extradata[:4]) == Marker {
		extradata = extradata[min(8, len(extradata)):]
	}
	if len(extradata) < StreamInfoSize {
		return nil
	}
	return extradata[:StreamInfoSize]
}

// ParseBlockHeader reads the header of a metadata block.
//
// Parameters:
//   - header: the 4 bytes of the header.
func ParseBlockHeader(header []byte) (kind BlockType, size int, last bool) {
	return BlockType(header[0] & 0x7F), int(header[1])<<16 | int(header[2])<<8 | int(header[3]), header[0]&0x80 != 0
}

// frameHeader is the contents of a frame header.
type frameHeader struct {
	sampleRate int // Zero if only the stream has it.
	channels   int
	bitsPerRaw int // Zero if only the stream has it.
	blockSize  int
	mode       stereoMode
	number     int64 // The number of the first sample if variable is true. If not, the number of the frame.
	variable   bool  // The number of samples in a frame can change.
}

// readUTF8 reads a number with the coding of UTF-8, but with a maximum of 36 bits. The result is negative if it is
// not correct.
//
// Parameters:
//   - r: the reader.
func readUTF8(r *bitio.Reader) int64 {
	first := r.Bits(8)
	if first < 0x80 {
		return int64(first)
	}
	if first < 0xC0 || first == 0xFF {
		return -1
	}
	// The number of ones at the start is the number of bytes.
	mask, value := uint32(0x40), int64(first)
	count := 0
	for ; first&mask != 0; mask >>= 1 {
		count++
	}
	value &= int64(mask) - 1
	for range count {
		b := r.Bits(8)
		if b>>6 != 2 {
			return -1
		}
		value = value<<6 | int64(b&0x3F)
	}
	return value
}

// writeUTF8 is the opposite of [readUTF8].
//
// Parameters:
//   - w: the writer.
//   - v: the number.
func writeUTF8(w *bitio.Writer, v uint32) {
	if v < 0x80 {
		w.Bits(8, v)
		return
	}
	size := utf8Size(v)
	shift := (size - 1) * 6
	w.Bits(8, (256-(256>>size))|v>>shift)
	for shift > 0 {
		shift -= 6
		w.Bits(8, 0x80|v>>shift&0x3F)
	}
}

// parseFrameHeader reads the header of a frame.
//
// Parameters:
//   - r: the reader. It must be at the start of its data.
//   - data: the data of the reader.
func parseFrameHeader(r *bitio.Reader, data []byte) (h frameHeader, err error) {
	bad := func(what string, v int) (frameHeader, error) {
		return h, fmt.Errorf("%s %d in a frame header: %w", what, v, avutil.ErrInvalidData)
	}
	if sync := r.Bits(15); sync != 0x7FFC {
		return bad("sync code", int(sync))
	}
	h.variable = r.Flag()
	blockCode, rateCode, mode := int(r.Bits(4)), int(r.Bits(4)), int(r.Bits(4))
	switch {
	case mode < maxChannels:
		h.channels, h.mode = mode+1, independent
	case mode < maxChannels+int(midSide):
		h.channels, h.mode = 2, stereoMode(mode-maxChannels+1)
	default:
		return bad("channel mode", mode)
	}
	sizeCode := int(r.Bits(3))
	if h.bitsPerRaw = sampleSizes[sizeCode]; sizeCode == 3 {
		return bad("sample size code", sizeCode)
	}
	if r.Flag() {
		return bad("reserved bit", 1)
	}
	if h.number = readUTF8(r); h.number < 0 {
		return bad("frame number", int(h.number))
	}
	switch blockCode {
	case 0:
		return bad("block size code", blockCode)
	case 6:
		h.blockSize = int(r.Bits(8)) + 1
	case 7:
		h.blockSize = int(r.Bits(16)) + 1
	default:
		h.blockSize = blockSizes[blockCode]
	}
	switch rateCode {
	case 12:
		h.sampleRate = int(r.Bits(8)) * 1000
	case 13:
		h.sampleRate = int(r.Bits(16))
	case 14:
		h.sampleRate = int(r.Bits(16)) * 10
	case 15:
		return bad("sample rate code", rateCode)
	default:
		h.sampleRate = sampleRates[rateCode]
	}
	r.Skip(8)
	if end := r.Position() / 8; end > len(data) || crc.ATM8.Update(0, data[:end]) != 0 {
		return bad("checksum", 0)
	}
	return h, nil
}
