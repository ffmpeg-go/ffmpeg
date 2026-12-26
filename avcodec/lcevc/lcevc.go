// The LCEVC enhancement stream (MPEG-5 part 2)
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

// Ported to Go from libavcodec/lcevc_parser.c, lcevc_parse.h, lcevctab.c and bsf/extract_extradata.c in FFmpeg 9.1.

// Package lcevc finds the frames in an LCEVC stream and reads their headers. LCEVC adds detail to a video stream of a
// different codec.
package lcevc

import (
	"fmt"
	"iter"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the types of blocks in a NAL unit.
const (
	SequenceConfig = 0
	GlobalConfig   = 1
	PictureConfig  = 2
	EncodedData    = 3
	AdditionalInfo = 5
	Filler         = 6
)

// HeaderSize is the number of bytes in the header of a NAL unit.
const HeaderSize = 2

// customSize is the number for a picture size that is not in sizes.
const customSize = 63

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "lcevc", Codecs: []avcodec.ID{"lcevc"}, New: func() avcodec.FrameParser { return &parser{} },
	})
}

// Block is a part of a NAL unit.
type Block struct {
	Kind int
	Size int    // The number of bytes of the block with its header.
	Data []byte // The contents.
}

// Blocks returns the blocks of a NAL unit. If a block is not correct, the result has the blocks before it and an error.
//
// Parameters:
//   - payload: the contents of the unit without the header and without the bytes that prevent an incorrect start code.
func Blocks(payload []byte) (blocks []Block, err error) {
	for len(payload) > 1 {
		r := bitio.NewReader(payload)
		size, kind := uint64(r.Bits(3)), int(r.Bits(5))
		const reserved, long = 6, 7
		if size == long { // The size is a number with 7 bits in each byte.
			size = 0
			for more := true; more && r.Left() > 0 && size < 1<<32; {
				more = r.Flag()
				size = size<<7 | uint64(r.Bits(7))
			}
		} else if size == reserved {
			size = uint64(len(payload))
		}
		start := uint64(r.Position() / 8)
		if start+size >= uint64(len(payload)) {
			return blocks, fmt.Errorf("a block of an LCEVC unit is not correct: %w", avutil.ErrInvalidData)
		}
		size += start
		blocks = append(blocks, Block{Kind: kind, Size: int(size), Data: payload[start:size]})
		payload = payload[size:]
	}
	return blocks, nil
}

// pictureBlocks returns the blocks of the units with a picture. It ignores the blocks after a damaged one.
//
// Parameters:
//   - units: the units of a packet.
func pictureBlocks(units iter.Seq[[]byte]) iter.Seq2[byte, []Block] {
	return func(yield func(byte, []Block) bool) {
		for unit := range units {
			kind, ok := nal.LCEVC.Type(unit)
			if !ok || kind != nal.LCEVCSlice && kind != nal.LCEVCKeySlice {
				continue
			}
			blocks, _ := Blocks(nal.Payload(unit, HeaderSize)[HeaderSize:])
			if !yield(kind, blocks) {
				return
			}
		}
	}
}

// ReadGrade returns the profile and the level of a stream.
//
// Parameters:
//   - extradata: the global header, as units with start codes or as the configuration record of MP4.
func ReadGrade(extradata []byte) (profile, level int, err error) {
	const recordSize = 13
	if len(extradata) >= recordSize && extradata[0] == 1 {
		return int(extradata[1]), int(extradata[2]), nil
	}
	for _, blocks := range pictureBlocks(nal.Units(extradata)) {
		for _, block := range blocks {
			if block.Kind == SequenceConfig && len(block.Data) > 0 {
				return int(block.Data[0] >> 4), int(block.Data[0] & 0xF), nil
			}
		}
	}
	return 0, 0, fmt.Errorf("the global header of LCEVC has no configuration: %w", avutil.ErrInvalidData)
}

// parser finds the frames in an LCEVC stream.
type parser struct {
	avcodec.Combiner
	started   bool
	sizeBytes int // The number of bytes in the size of a NAL unit. It is zero if the stream has start codes.
}

// Parse implements [avcodec.FrameParser].
func (l *parser) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	if extra := stream.Extradata; !l.started && len(extra) > 4 {
		l.started = true
		if extra[0] != 0 {
			l.sizeBytes = int(extra[4]>>6) + 1
		}
	}
	frame, used := l.Split(p, data, l.findEnd)
	if len(frame) == 0 {
		return nil, used
	}
	p.Picture, p.Key, p.Structure = avutil.PictureUnknown, avcodec.KeyNo, avcodec.StructureUnknown
	units := nal.Units(frame)
	if l.sizeBytes > 0 {
		units = nal.SizedUnits(frame, l.sizeBytes)
	}
	for kind, blocks := range pictureBlocks(units) {
		if kind == nal.LCEVCKeySlice {
			p.Key = avcodec.KeyYes
		}
		for _, block := range blocks {
			switch r := bitio.NewReader(block.Data); block.Kind {
			case SequenceConfig:
				stream.Profile, stream.Level = avcodec.KnownGrade(int(r.Bits(4))), avcodec.KnownGrade(int(r.Bits(4)))
			case GlobalConfig:
				readGlobal(p, &r)
			}
		}
	}
	return frame, used
}

// findEnd returns the position of the end of the frame. A frame has one unit with a picture.
//
// Parameters:
//   - data: the next bytes of the stream.
func (l *parser) findEnd(data []byte) int {
	const extra = 3 // The number of bytes that the function examines after a start code.
	for i, state := range l.Codes(data, extra) {
		if kind := byte(state >> 17 & 0x1F); kind != nal.LCEVCSlice && kind != nal.LCEVCKeySlice {
			continue
		}
		if !l.Started {
			l.Started = true
			continue
		}
		l.Started = false
		end := i - (2 + extra)
		if state>>48&0xFF == 0 { // The start code has 4 bytes.
			end--
		}
		return end
	}
	return avcodec.NotFound
}

// readGlobal reads the format of the picture.
//
// Parameters:
//   - p: the parser. The function sets the size and the pixel format.
//   - r: the block.
func readGlobal(p *avcodec.Parser, r *bitio.Reader) {
	g := ParseGlobal(r)
	p.Format = formats[g.Depth][g.Chroma]
	p.Width, p.Height = g.Width, g.Height
}

// Global is the part of a block of the type [GlobalConfig] that describes the format of the picture.
type Global struct {
	Chroma        int // The number of the chroma format, as in H.264.
	Depth         int // The bit depth minus 8, divided by two.
	Width, Height int // The size of the picture, or zero if its number has no meaning.
}

// ParseGlobal reads the format of the picture.
//
// Parameters:
//   - r: the block.
func ParseGlobal(r *bitio.Reader) (g Global) {
	hasPlanes := r.Flag()
	size := r.Bits(6)
	r.Skip(1)
	g.Chroma = int(r.Bits(2))
	r.Skip(2)
	g.Depth = int(r.Bits(2))
	if size < customSize {
		if size < uint32(len(sizes)) {
			g.Width, g.Height = sizes[size][0], sizes[size][1]
		}
		return g
	}

	// These fields change the number of bits before the size.
	hasStepWidth := r.Flag()
	r.Skip(3)
	upsampling := r.Bits(3)
	hasFilter := r.Flag()
	r.Skip(4)
	tiles := r.Bits(2)
	r.Skip(4)
	const customTiles = 3
	for _, field := range []struct {
		present bool
		size    int
	}{
		{hasPlanes, 4}, {hasStepWidth, 8}, {upsampling != 0, 64}, {hasFilter, 8}, {tiles == customTiles, 32}, {tiles != 0, 8},
	} {
		if field.present {
			r.Skip(field.size)
		}
	}
	g.Width, g.Height = int(r.Bits(16)), int(r.Bits(16))
	return g
}

// formats gives the pixel format for each bit depth, for the formats gray, 4:2:0, 4:2:2 and 4:4:4.
var formats = [4][4]avutil.PixelFormat{
	{avutil.PixelFormatGRAY8, avutil.PixelFormatYUV420P, avutil.PixelFormatYUV422P, avutil.PixelFormatYUV444P},
	{
		avutil.PixelFormatGRAY10LE, avutil.PixelFormatYUV420P10LE, avutil.PixelFormatYUV422P10LE, avutil.PixelFormatYUV444P10LE,
	},
	{
		avutil.PixelFormatGRAY12LE, avutil.PixelFormatYUV420P12LE, avutil.PixelFormatYUV422P12LE, avutil.PixelFormatYUV444P12LE,
	},
	{
		avutil.PixelFormatGRAY14LE, avutil.PixelFormatYUV420P14LE, avutil.PixelFormatYUV422P14LE, avutil.PixelFormatYUV444P14LE,
	},
}

// sizes gives the width and the height for the number of a picture size.
var sizes = [...][2]int{
	{0, 0},
	{360, 200}, {400, 240}, {480, 320}, {640, 360},
	{640, 480}, {768, 480}, {800, 600}, {852, 480},
	{854, 480}, {856, 480}, {960, 540}, {960, 640},
	{1024, 576}, {1024, 600}, {1024, 768}, {1152, 864},
	{1280, 720}, {1280, 800}, {1280, 1024}, {1360, 768},
	{1366, 768}, {1400, 1050}, {1440, 900}, {1600, 1200},
	{1680, 1050}, {1920, 1080}, {1920, 1200}, {2048, 1080},
	{2048, 1152},
	{2048, 1536}, {2160, 1440}, {2560, 1440}, {2560, 1600},
	{2560, 2048}, {3200, 1800}, {3200, 2048}, {3200, 2400},
	{3440, 1440}, {3840, 1600}, {3840, 2160}, {3840, 2400},
	{4096, 2160}, {4096, 3072}, {5120, 2880}, {5120, 3200},
	{5120, 4096}, {6400, 4096}, {6400, 4800}, {7680, 4320},
	{7680, 4800},
}
