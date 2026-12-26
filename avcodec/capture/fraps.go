// Fraps decoder
// Copyright (c) 2005 Roine Gustafsson
// Copyright (c) 2006 Konstantin Shishkov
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

// Ported to Go from libavcodec/fraps.c in FFmpeg 9.1.

package capture

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/losslessvideo"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the properties of a packet with Huffman codes.
const (
	frapsPlanes    = 3
	frapsTableSize = 4 * 256 // The size of the table with the number of times that each value occurs.
)

// fraps decodes the codec of the program Fraps. All pictures are independent. The versions with an odd number have the color
// model RGB, and the other ones have the color model YUV.
type fraps struct {
	picture.Base
	threads picture.Threads
	words   [frapsPlanes][]byte // The data of each plane with the correct sequence of bytes.
	planes  [frapsPlanes][]byte // The values of the pixels in the color model RGB, for each component.
}

// openFraps makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options.
func openFraps(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
	return &fraps{Base: picture.NewBase(stream), threads: picture.ReadThreads(options)}, nil
}

// ReadPicture implements [picture.Reader].
func (d *fraps) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const (
		isSame        = 1 << 31 // The picture is the same as the previous picture.
		isPadded      = 1 << 30 // The header has 8 bytes.
		newest        = 5
		firstHuffman  = 2
		emptySize     = 8 // The size of a packet with Huffman codes that does not change the picture.
		paletteSize   = 4 * 256
		paletteFormat = 2
	)
	data := packet.Data
	if len(data) < 4 {
		return nil, picture.Invalid("size of the packet")
	}
	header := binary.LittleEndian.Uint32(data)
	version := int(header & 0xff)
	hasPalette := version == 1 && data[1] == paletteFormat
	if version > newest {
		return nil, picture.Unsupported("version")
	}
	headerSize := 4
	if header&isPadded != 0 {
		headerSize = 8
	}
	pixels := d.Stream.Width * d.Stream.Height
	size := headerSize
	switch {
	case hasPalette:
		size += pixels + paletteSize
	case version == 1:
		size += pixels * 3
	case version == 0:
		size += pixels * 3 / 2
	default:
		size = len(data)
	}
	if version < firstHuffman && !hasPalette && header&isSame != 0 || version >= firstHuffman && len(data) == emptySize {
		return nil, nil
	}
	if len(data) != size {
		return nil, picture.Invalid("size of the packet")
	}
	data = data[min(headerSize, len(data)):]

	d.Stream.PixelFormat, d.Stream.Color = avutil.PixelFormatYUVJ420P, avutil.Color{Space: avutil.SpaceBT709, Range: avutil.RangeFull}
	if version&1 != 0 {
		d.Stream.PixelFormat, d.Stream.Color = avutil.PixelFormatBGR24, avutil.Color{Space: avutil.SpaceUnspecified}
		if hasPalette {
			d.Stream.PixelFormat = avutil.PixelFormatPAL8
		}
	}
	var parts [frapsPlanes][]byte
	if version >= firstHuffman {
		var err error
		if parts, err = splitFraps(data); err != nil {
			return nil, err
		}
	}
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	switch {
	case version >= firstHuffman && version&1 != 0:
		err = d.decodeRGB(f, parts)
	case version >= firstHuffman:
		err = d.decodeYUV(f, parts)
	case hasPalette:
		colors := avutil.View[uint32](data[:paletteSize])
		for i, color := range colors {
			picture.Palette(f)[i] = color | picture.Opaque
		}
		copyRows(f, data[paletteSize:], f.Width, false)
	case version == 1:
		copyRows(f, data, 3*f.Width, true)
	default:
		err = copyFrapsYUV(f, data)
	}
	if err != nil {
		f.Release()
		return nil, err
	}
	return f, nil
}

// copyRows copies the rows of a picture without compression.
//
// Parameters:
//   - f: the frame, which has one plane.
//   - src: the rows without space between them.
//   - size: the number of bytes in a row.
//   - isFlipped: true if the last row is the first one in src.
func copyRows(f *avutil.Frame, src []byte, size int, isFlipped bool) {
	dst := newPlane(f, 0, isFlipped)
	for y := range f.Height {
		copy(dst.row(y)[:size], src[y*size:])
	}
}

// copyFrapsYUV copies a picture of version 0. It has groups with 8 pixels of two rows and their chroma values.
//
// Parameters:
//   - f: the frame.
//   - src: the groups.
func copyFrapsYUV(f *avutil.Frame, src []byte) error {
	const (
		luma   = 8
		chroma = 4
	)
	if f.Width%luma != 0 || f.Height%2 != 0 {
		return picture.Invalid("size of the picture")
	}
	r := bitio.NewBytes(src)
	for y := range f.Height / 2 {
		first, second := picture.Row(f, 0, 2*y), picture.Row(f, 0, 2*y+1)
		u, v := picture.Row(f, 1, y), picture.Row(f, 2, y)
		for x := 0; x < f.Width; x += luma {
			r.Read(first[x:][:luma])
			r.Read(second[x:][:luma])
			r.Read(u[x/2:][:chroma])
			r.Read(v[x/2:][:chroma])
		}
	}
	return nil
}

// splitFraps finds the planes of a packet with Huffman codes.
//
// Parameters:
//   - data: the packet after the header.
func splitFraps(data []byte) (planes [frapsPlanes][]byte, err error) {
	const headerSize = 4 + 4*frapsPlanes
	if len(data) < headerSize+frapsPlanes*frapsTableSize || string(data[:4]) != "FPSx" {
		return planes, picture.Invalid("header")
	}
	end := len(data)
	for i := frapsPlanes - 1; i >= 0; i-- {
		start := int(binary.LittleEndian.Uint32(data[4+4*i:]))
		if start+frapsTableSize > end {
			return planes, picture.Invalid("position of a plane")
		}
		planes[i], end = data[start:end], start
	}
	return planes, nil
}

// decodeYUV decodes a picture of the versions 2 and 4.
//
// Parameters:
//   - f: the frame.
//   - parts: the data of each plane.
func (d *fraps) decodeYUV(f *avutil.Frame, parts [frapsPlanes][]byte) error {
	var errs [frapsPlanes]error
	d.threads.Each(len(parts), func(i int) {
		width, height, top := f.Width, f.Height, byte(0)
		if i > 0 {
			width, height, top = width>>1, height>>1, gray
		}
		errs[i] = d.decodePlane(parts[i], f.Data[i], width, height, f.Linesize[i], i, top)
	})
	return firstError(errs[:])
}

// decodeRGB decodes a picture of the versions 3 and 5. The blue and red values are the differences to the green value.
//
// Parameters:
//   - f: the frame.
//   - parts: the data of each component.
func (d *fraps) decodeRGB(f *avutil.Frame, parts [frapsPlanes][]byte) error {
	width := f.Width
	var errs [frapsPlanes]error
	d.threads.Each(len(parts), func(i int) {
		if size := width * f.Height; len(d.planes[i]) != size {
			d.planes[i] = make([]byte, size)
		}
		errs[i] = d.decodePlane(parts[i], d.planes[i], width, f.Height, width, i, 0)
	})
	if err := firstError(errs[:]); err != nil {
		return err
	}
	dst := newPlane(f, 0, true)
	for y := range f.Height {
		row := dst.row(y)[:3*width]
		blue, green, red := d.planes[0][y*width:][:width], d.planes[1][y*width:][:width], d.planes[2][y*width:][:width]
		for x, g := range green {
			pixel := row[3*x : 3*x+3 : 3*x+3]
			pixel[0], pixel[1], pixel[2] = blue[x]+g, g, red[x]+g
		}
	}
	return nil
}

// firstError returns the first error of a list, or nil.
//
// Parameters:
//   - errs: the list.
func firstError(errs []error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// decodePlane decodes one plane. Each value is the difference to the value above it.
//
// Parameters:
//   - src: the table and the codes.
//   - dst: gets the values.
//   - width, height: the size of the plane.
//   - stride: the distance between two rows.
//   - buffer: the number of the buffer that the function can use.
//   - top: the value above the first row.
func (d *fraps) decodePlane(src, dst []byte, width, height, stride, buffer int, top byte) error {
	var counts [frapsTableSize / 4]uint32
	sum := uint64(0)
	for i := range counts {
		counts[i] = binary.LittleEndian.Uint32(src[4*i:])
		sum += uint64(counts[i])
	}
	if sum > math.MaxInt32 {
		return picture.Invalid("table")
	}
	codes, err := bitio.NewVLC(12, bitio.HuffmanCodes(counts[:], false, false))
	if err != nil {
		return picture.Invalid("table")
	}
	table := losslessvideo.NewTable[uint8](codes)
	d.words[buffer] = losslessvideo.SwapWords(d.words[buffer], src[frapsTableSize:])
	r := bitio.NewReader(d.words[buffer])
	for y := range height {
		row := dst[y*stride:][:width]
		for x := table.Read(&r, row); x < width; x++ {
			row[x] = byte(r.VLC(codes))
			if r.Left() < 0 {
				return picture.Invalid("number of codes")
			}
		}
		if y > 0 {
			losslessvideo.AddRow(row, dst[(y-1)*stride:], allBits)
		} else if top != 0 {
			for x := range row {
				row[x] += top
			}
		}
	}
	return nil
}
