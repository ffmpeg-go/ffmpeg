// DVB subtitle encoder
// Copyright (c) 2005 Fabrice Bellard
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

// Ported to Go from libavcodec/dvbsubenc.c in FFmpeg 9.1.

package bitmapsub

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	const depthOption = "min_bpp"
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: dvbName, LongName: dvbLongName, ID: avcodec.DVBSubtitle, Type: avcodec.Subtitle, Options: []string{depthOption},
		},
		New: func(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
			depth := options.Int(depthOption, 4, 2, 8)
			if depth != 2 && depth != 4 && depth != 8 {
				return nil, fmt.Errorf("a pixel cannot have %d bits", depth)
			}
			return &dvbEncoder{Format: ass.NewFormat(frames, avcodec.DVBSubtitle), fewestColors: 1 << depth}, nil
		},
	})
}

// dvbEncoder is the encoder for DVB subtitles. It makes two packets from each subtitle. The second packet removes the subtitle.
type dvbEncoder struct {
	ass.Format
	fewestColors int // The smallest number of colors. Some players do not support images with few colors.
	version      byte
	data         []byte
}

// Encode implements [avcodec.Encoder].
func (e *dvbEncoder) Encode(f *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if f == nil {
		return nil
	}
	for _, packet := range []struct {
		time    uint32
		regions []avutil.SubtitleRegion
	}{{f.Subtitle.Start, f.Subtitle.Regions}, {f.Subtitle.End, nil}} {
		if err := e.write(packet.regions); err != nil {
			return err
		}
		p := ass.NewPacket(f, e.data)
		p.PTS += int64(packet.time) * 1000
		p.DTS = p.PTS
		if err := emit(p); err != nil {
			return err
		}
	}
	return nil
}

// segment adds a segment.
//
// Parameters:
//   - kind: the type of the segment.
//   - write: adds the contents.
func (e *dvbEncoder) segment(kind byte, write func()) {
	const page = 1
	e.data = append(e.data, dvbMark, kind, 0, page, 0, 0)
	start := len(e.data)
	write()
	binary.BigEndian.PutUint16(e.data[start-2:], uint16(len(e.data)-start))
}

// numbers adds numbers with 16 bits.
//
// Parameters:
//   - values: the numbers.
func (e *dvbEncoder) numbers(values ...int) {
	for _, value := range values {
		e.data = binary.BigEndian.AppendUint16(e.data, uint16(value))
	}
}

// depthOf returns the number of bits for a pixel: 1 for 2 bits, 2 for 4 bits and 3 for 8 bits.
//
// Parameters:
//   - r: the image.
func (e *dvbEncoder) depthOf(r *avutil.SubtitleRegion) int {
	switch colors := max(e.fewestColors, len(r.Palette)); {
	case colors <= 4:
		return 1
	case colors <= 16:
		return 2
	}
	return 3
}

// write makes a packet.
//
// Parameters:
//   - regions: the images. If there are none, the packet removes the subtitle before it.
func (e *dvbEncoder) write(regions []avutil.SubtitleRegion) error {
	const duration, modeChange, mostRegions, longestSide = 30, 2, 255, 0xFFFF
	if len(regions) > mostRegions {
		return errTooLarge
	}
	for _, r := range regions {
		if r.Pixels == nil {
			return errOnlyImages
		}
		if r.Width > longestSide || r.Height > longestSide {
			return errTooLarge
		}
	}
	e.data = nil
	if width, height := e.Stream.Width, e.Stream.Height; width > 0 && height > 0 {
		e.segment(dvbScreen, func() {
			e.data = append(e.data, 0)
			e.numbers(width-1, height-1)
		})
	}
	e.segment(dvbPage, func() {
		e.data = append(e.data, duration, e.version<<4|modeChange<<2|3)
		for i, r := range regions {
			e.data = append(e.data, byte(i), 0xFF)
			e.numbers(r.X, r.Y)
		}
	})
	for i := range regions {
		e.writePalette(i, &regions[i])
	}
	for i := range regions {
		r := &regions[i]
		depth := e.depthOf(r)
		e.segment(dvbRegion, func() {
			e.data = append(e.data, byte(i), e.version<<4|7)
			e.numbers(r.Width, r.Height)
			e.data = append(e.data, byte(depth<<5|depth<<2|3), byte(i), 0, 3)
			e.numbers(i, 0, 0xF000) // The object and its position.
		})
	}
	for i := range regions {
		if err := e.writeObject(i, &regions[i]); err != nil {
			return err
		}
	}
	e.segment(dvbEnd, func() {})
	if len(e.data) > largestPacket {
		return errTooLarge
	}
	e.version = (e.version + 1) & 15
	return nil
}

// writePalette adds the colors of an image.
//
// Parameters:
//   - number: the number of the image.
//   - r: the image.
func (e *dvbEncoder) writePalette(number int, r *avutil.SubtitleRegion) {
	depth := e.depthOf(r)
	e.segment(dvbPalette, func() {
		e.data = append(e.data, byte(number), 15)
		for i, color := range r.Palette {
			y, cb, cr := toYCbCr(color)
			e.data = append(e.data, byte(i), 1<<(8-depth)|0x1F, y, cr, cb, 255-byte(color>>24))
		}
	})
}

// writeObject adds the pixels of an image. As in C, the last row is not in the packet if the height is odd.
//
// Parameters:
//   - number: the number of the image.
//   - r: the image.
func (e *dvbEncoder) writeObject(number int, r *avutil.SubtitleRegion) error {
	appendRow, bitsPerPixel := appendDVBRow2, 3
	switch e.depthOf(r) {
	case 2:
		appendRow, bitsPerPixel = appendDVBRow4, 6
	case 3:
		appendRow, bitsPerPixel = appendDVBRow8, 12
	}
	even := *r
	even.Height &^= 1
	tooLarge := false
	e.segment(dvbObject, func() {
		e.numbers(number)
		e.data = append(e.data, e.version<<4|1)
		sizesAt := len(e.data)
		e.numbers(0, 0)
		for field := range 2 {
			start := len(e.data)
			for row := range fieldRows(&even, field) {
				if (largestPacket-len(e.data))*8 < r.Width*bitsPerPixel+32 {
					tooLarge = true
					return
				}
				e.data = append(appendRow(e.data, row), dvbEndOfRow)
			}
			binary.BigEndian.PutUint16(e.data[sizesAt+2*field:], uint16(len(e.data)-start))
		}
	})
	if tooLarge {
		return errTooLarge
	}
	return nil
}

// appendDVBRow2 adds a row with 2 bits in each pixel.
//
// Parameters:
//   - out: the packet.
//   - row: the pixels.
func appendDVBRow2(out, row []byte) []byte {
	var w bitio.Writer
	for len(row) > 0 {
		color, length := uint32(row[0]), runAt(row)
		switch {
		case color == 0 && length == 2:
			w.Bits(6, 0b00_00_01)
		case length >= 3 && length <= 10:
			w.Bits(3, 0b00_1)
			w.Bits(3, uint32(length-3))
			w.Bits(2, color)
		case length >= 12 && length <= 27:
			w.Bits(6, 0b00_00_10)
			w.Bits(4, uint32(length-12))
			w.Bits(2, color)
		case length >= 29:
			length = min(length, 29+0xFF)
			w.Bits(6, 0b00_00_11)
			w.Bits(8, uint32(length-29))
			w.Bits(2, color)
		default:
			length = 1
			if w.Bits(2, color); color == 0 {
				w.Bits(2, 0b01)
			}
		}
		row = row[length:]
	}
	w.Bits(6, 0)
	return append(append(out, dvbPixels2), w.Bytes()...)
}

// appendDVBRow4 adds a row with 4 bits in each pixel.
//
// Parameters:
//   - out: the packet.
//   - row: the pixels.
func appendDVBRow4(out, row []byte) []byte {
	var w bitio.Writer
	for len(row) > 0 {
		color, length := uint32(row[0]), runAt(row)
		switch {
		case color == 0 && length == 2:
			w.Bits(8, 0x0D)
		case color == 0 && length >= 3 && length <= 9:
			w.Bits(8, uint32(length-2))
		case length >= 4 && length <= 7:
			w.Bits(8, uint32(0x08+length-4))
			w.Bits(4, color)
		case length >= 9 && length <= 24:
			w.Bits(8, 0x0E)
			w.Bits(4, uint32(length-9))
			w.Bits(4, color)
		case length >= 25:
			length = min(length, 25+0xFF)
			w.Bits(8, 0x0F)
			w.Bits(8, uint32(length-25))
			w.Bits(4, color)
		default:
			length = 1
			if w.Bits(4, color); color == 0 {
				w.Bits(4, 0x0C)
			}
		}
		row = row[length:]
	}
	w.Bits(8, 0)
	return append(append(out, dvbPixels4), w.Bytes()...)
}

// appendDVBRow8 adds a row with 8 bits in each pixel.
//
// Parameters:
//   - out: the packet.
//   - row: the pixels.
func appendDVBRow8(out, row []byte) []byte {
	const longest = 127
	out = append(out, dvbPixels8)
	for len(row) > 0 {
		color, length := row[0], min(runAt(row), longest)
		switch {
		case color == 0:
			out = append(out, 0, byte(length))
		case length > 2:
			out = append(out, 0, 0x80|byte(length), color)
		default:
			out = append(out, row[:length]...)
		}
		row = row[length:]
	}
	return append(out, 0, 0)
}
