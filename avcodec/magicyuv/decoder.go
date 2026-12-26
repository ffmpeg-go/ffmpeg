// Decoder for MagicYUV
// Copyright (c) 2016 Paul B Mahol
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

// Ported to Go from libavcodec/magicyuv.c in FFmpeg 9.1.

// Package magicyuv contains the decoder for MagicYUV, a lossless video codec.
package magicyuv

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/losslessvideo"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	picture.Register(avcodec.Descriptor{Name: "magicyuv", LongName: "MagicYUV video", Options: []string{"threads"}}, openDecoder)
}

// formats has the pixel format for each value in the header.
var formats = map[byte]avutil.PixelFormat{
	0x65: avutil.PixelFormatGBRP,
	0x66: avutil.PixelFormatGBRAP,
	0x67: avutil.PixelFormatYUV444P,
	0x68: avutil.PixelFormatYUV422P,
	0x69: avutil.PixelFormatYUV420P,
	0x6a: avutil.PixelFormatYUVA444P,
	0x6b: avutil.PixelFormatGRAY8,
	0x6c: avutil.PixelFormatYUV422P10LE,
	0x6d: avutil.PixelFormatGBRP10LE,
	0x6e: avutil.PixelFormatGBRAP10LE,
	0x6f: avutil.PixelFormatGBRP12LE,
	0x70: avutil.PixelFormatGBRAP12LE,
	0x71: avutil.PixelFormatGBRP14LE,
	0x72: avutil.PixelFormatGBRAP14LE,
	0x73: avutil.PixelFormatGRAY10LE,
	0x76: avutil.PixelFormatYUV444P10LE,
	0x7b: avutil.PixelFormatYUV420P10LE,
}

// decoder makes pictures from MagicYUV packets.
type decoder struct {
	picture.Base
	threads picture.Threads
	header
	planes []plane
}

// header has the properties of a frame.
type header struct {
	isRGB        bool
	isInterlaced bool
	depth        int // The number of bits of a sample.
	sliceHeight  int
	slices       int // The number of slices.
}

// plane is one component of a frame.
type plane struct {
	index          int // The number of the plane in the frame.
	shiftX, shiftY int
	slices         [][]byte
	bytes          *losslessvideo.Table[uint8]
	numbers        *losslessvideo.Table[uint16]
}

// openDecoder makes a decoder.
//
// Parameters: refer to [avcodec.DecoderDescriptor].
func openDecoder(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
	return &decoder{Base: picture.NewBase(stream), threads: picture.ReadThreads(options)}, nil
}

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	if err := d.readHeader(packet.Data); err != nil {
		return nil, err
	}
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	d.threads.Each(d.slices, func(i int) {
		if d.depth == 8 {
			decodeSlice(d, f, i, func(p *plane) *losslessvideo.Table[uint8] { return p.bytes })
		} else {
			decodeSlice(d, f, i, func(p *plane) *losslessvideo.Table[uint16] { return p.numbers })
		}
	})
	return f, nil
}

// readHeader reads the properties of a frame, the positions of the slices and the codes.
//
// Parameters:
//   - data: the data of a packet.
func (d *decoder) readHeader(data []byte) error {
	const smallest = 32 // The smallest size of the header.
	src := bitio.NewBytes(data)
	if len(data) < smallest+4 || string(src.Next(4)) != "MAGY" {
		return picture.Invalid("start of a frame")
	}
	size := int(src.Little32())
	if size < smallest || size >= len(data) {
		return picture.Invalid("size of the header")
	}
	if src.Byte() != 7 {
		return picture.Unsupported("version")
	}
	format, ok := formats[src.Byte()]
	if !ok {
		return picture.Unsupported("pixel format")
	}
	d.setFormat(format)
	src.Skip(1)
	matrix, flags := src.Byte(), src.Byte()
	d.isInterlaced = flags&2 != 0
	d.setColor(matrix, flags&4 != 0)
	src.Skip(3)
	width, height := int(int32(src.Little32())), int(int32(src.Little32()))
	if err := d.SetSize(width, height); err != nil {
		return err
	}
	if int(src.Little32()) != width {
		return picture.Unsupported("width of a slice")
	}
	if err := d.setSliceHeight(int(int32(src.Little32())), height); err != nil {
		return err
	}
	src.Skip(4)

	if src.Left() <= d.slices*len(d.planes)*5 {
		return picture.Invalid("size of a frame")
	}
	first := 0 // The position of the first slice of the first plane.
	for i := range d.planes {
		start, err := d.planes[i].readSlices(&src, data[size:], d.slices)
		if err != nil {
			return err
		}
		if i == 0 {
			first = size + start
		}
	}
	if int(src.Byte()) != len(d.planes) {
		return picture.Invalid("number of planes")
	}
	src.Skip(d.slices * len(d.planes))
	if first-src.Position() < 2 {
		return picture.Invalid("size of the Huffman codes")
	}
	return d.readCodes(data[src.Position():first])
}

// setFormat sets the pixel format and the properties of the planes.
//
// Parameters:
//   - format: the pixel format.
func (d *decoder) setFormat(format avutil.PixelFormat) {
	d.Stream.PixelFormat = format
	info := format.Descriptor()
	d.depth = info.Component[0].Depth
	d.isRGB = info.Flags&avutil.PixelRGB != 0
	d.planes = make([]plane, info.Planes())
	for i := range d.planes {
		p := &d.planes[i]
		p.index = i
		if d.isRGB && i < 2 {
			p.index = 1 - i // The order in the stream is blue, green, red.
		}
		if i == 1 || i == 2 {
			p.shiftX, p.shiftY = info.ChromaShiftX, info.ChromaShiftY
		}
	}
}

// setColor sets the color model. The function does not change it for RGB.
//
// Parameters:
//   - matrix: the value for the color space in the header.
//   - isFull: true if the samples have the full range.
func (d *decoder) setColor(matrix byte, isFull bool) {
	if d.isRGB {
		return
	}
	color := &d.Stream.Color
	switch matrix {
	case 1:
		color.Space = avutil.SpaceBT470BG
	case 2:
		color.Space = avutil.SpaceBT709
	}
	if color.Range = avutil.RangeLimited; isFull {
		color.Range = avutil.RangeFull
	}
}

// setSliceHeight sets the height of a slice and the number of slices.
//
// Parameters:
//   - sliceHeight: the height of a slice.
//   - height: the height of the picture.
func (d *decoder) setSliceHeight(sliceHeight, height int) error {
	shift := d.planes[min(1, len(d.planes)-1)].shiftY
	if sliceHeight <= 0 || sliceHeight&(1<<shift-1) != 0 {
		return picture.Invalid("height of a slice")
	}
	if d.isInterlaced {
		if last := height % sliceHeight; sliceHeight>>shift <= 1 || last != 0 && last>>shift < 2 {
			return picture.Invalid("height of an interlaced slice")
		}
	}
	d.sliceHeight = sliceHeight
	d.slices = (height-1)/sliceHeight + 1
	return nil
}

// readSlices finds the slices of a plane. It returns the position of the first one.
//
// Parameters:
//   - src: the table with the positions.
//   - data: the data after the header.
//   - count: the number of slices.
func (p *plane) readSlices(src *bitio.Bytes, data []byte, count int) (first int, err error) {
	p.slices = p.slices[:0]
	start := int(src.Little32())
	first = start
	for i := range count {
		end := len(data)
		if i < count-1 {
			end = int(src.Little32())
		}
		if start >= len(data) || end > len(data) || i < count-1 && end == len(data) || end-start < 2 {
			return 0, picture.Invalid("position of a slice")
		}
		p.slices = append(p.slices, data[start:end])
		start = end
	}
	return first, nil
}

// readCodes reads the lengths of the codes for all planes and makes the tables.
//
// Parameters:
//   - data: the lengths. The highest bit of a byte shows that the number of repetitions follows.
func (d *decoder) readCodes(data []byte) error {
	const (
		longest   = 32
		hasRepeat = 0x80
	)
	src := bitio.NewBytes(data)
	lengths := make([]uint8, 1<<d.depth)
	for i := range d.planes {
		for j := 0; j < len(lengths); {
			b := src.Byte()
			length, count := b&^hasRepeat, 1
			if b&hasRepeat != 0 {
				if src.Left() == 0 {
					return picture.Invalid("size of the Huffman codes")
				}
				count += int(src.Byte())
			}
			if length == 0 || length > longest || j+count > len(lengths) {
				return picture.Invalid("length of a Huffman code")
			}
			for range count {
				lengths[j] = length
				j++
			}
		}
		codes, err := losslessvideo.NewCodes(lengths, false)
		if err != nil {
			return err
		}
		if d.depth == 8 {
			d.planes[i].bytes = losslessvideo.NewTable[uint8](codes)
		} else {
			d.planes[i].numbers = losslessvideo.NewTable[uint16](codes)
		}
	}
	return nil
}
