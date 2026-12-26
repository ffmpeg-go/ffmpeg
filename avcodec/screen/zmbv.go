// Zip Motion Blocks Video decoder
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

// Ported to Go from libavcodec/zmbv.c in FFmpeg 9.1.

package screen

import (
	"crypto/subtle"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/inflate"
)

// zmbv decodes the video of the program DOSBox. A block can move, and then the packet can have the bits that change.
type zmbv struct {
	picture.Base
	stream   inflate.Decoder // It continues from one packet to the next.
	data     []byte          // The data of the packet without compression.
	palette  [768]byte       // Each color has a red, a green and a blue value.
	previous []byte          // The previous picture, without space between the rows.
	current  []byte

	ready                   bool // There was a correct independent picture.
	packed                  bool
	pixelSize               int
	blockWidth, blockHeight int
	vectorSize              int // The size of the vectors of all blocks.
}

// openZMBV makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openZMBV(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	if (stream.Width+255)*(stream.Height+64) > math.MaxInt32/4 {
		return nil, picture.Invalid("size of the picture")
	}
	return &zmbv{Base: picture.NewBase(stream), data: make([]byte, (stream.Width+255)*4*(stream.Height+64))}, nil
}

// These flags are in the first byte of a packet.
const (
	independent    = 1
	changesPalette = 2
)

// ReadPicture implements [picture.Reader].
func (z *zmbv) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const headerSize = 7
	flags, data := packet.Data[0], packet.Data[1:]
	size := 0
	if flags&independent != 0 {
		if len(packet.Data) < headerSize {
			return nil, picture.Invalid("size of the packet")
		}
		if err := z.readHeader([headerSize]byte(packet.Data)); err != nil {
			return nil, err
		}
		data, size = packet.Data[headerSize:], len(z.current)
	} else {
		size = z.vectorSize
	}
	hasPalette := z.Stream.PixelFormat == avutil.PixelFormatPAL8
	if hasPalette && flags&(changesPalette|independent) != 0 {
		size += len(z.palette)
	}
	if !z.ready {
		return nil, picture.Invalid("first picture")
	}
	data, err := z.unpack(data)
	if err != nil {
		return nil, err
	}
	if len(data) < size || flags&independent != 0 && len(data) > size {
		return nil, picture.Invalid("size of the data")
	}
	if flags&independent != 0 {
		if hasPalette {
			data = data[copy(z.palette[:], data):]
		}
		copy(z.current, data)
	} else {
		if hasPalette && flags&changesPalette != 0 {
			subtle.XORBytes(z.palette[:], z.palette[:], data)
			data = data[len(z.palette):]
		}
		if !z.readBlocks(data) {
			return nil, picture.Invalid("size of the blocks")
		}
	}
	f, err := z.NewFrame()
	if err != nil {
		return nil, err
	}
	setKind(f, flags&independent != 0)
	if hasPalette {
		colors := picture.Palette(f)
		for i := range len(z.palette) / 3 {
			rgb := z.palette[3*i:]
			colors[i] = picture.Opaque | uint32(rgb[0])<<16 | uint32(rgb[1])<<8 | uint32(rgb[2])
		}
	}
	stride := f.Width * z.pixelSize
	for y := range f.Height {
		copy(picture.Row(f, 0, y), z.current[y*stride:][:stride])
	}
	z.previous, z.current = z.current, z.previous
	return f, nil
}

// readHeader reads the header of an independent picture.
//
// Parameters:
//   - header: the header, which includes the flags.
func (z *zmbv) readHeader(header [7]byte) error {
	z.ready = false
	z.packed = header[3] != 0
	z.blockWidth, z.blockHeight = int(header[5]), int(header[6])
	if header[1] != 0 || header[2] != 1 || header[3] > 1 || z.blockWidth == 0 || z.blockHeight == 0 {
		return picture.Unsupported("header")
	}
	switch header[4] {
	case 4:
		z.Stream.PixelFormat, z.pixelSize = avutil.PixelFormatPAL8, 1
	case 5:
		z.Stream.PixelFormat, z.pixelSize = avutil.PixelFormatRGB555LE, 2
	case 6:
		z.Stream.PixelFormat, z.pixelSize = avutil.PixelFormatRGB565LE, 2
	case 7:
		z.Stream.PixelFormat, z.pixelSize = avutil.PixelFormatBGR24, 3
	case 8:
		z.Stream.PixelFormat, z.pixelSize = avutil.PixelFormatBGR0, 4
	default:
		return picture.Unsupported("pixel format")
	}
	z.stream.Reset(inflate.Zlib)
	width, height := z.Stream.Width, z.Stream.Height
	if size := width * height * z.pixelSize; len(z.current) != size {
		z.current, z.previous = make([]byte, size), make([]byte, size)
	}
	columns, rows := (width+z.blockWidth-1)/z.blockWidth, (height+z.blockHeight-1)/z.blockHeight
	z.vectorSize = (columns*rows*2 + 3) &^ 3
	z.ready = true
	return nil
}

// unpack removes the compression.
//
// Parameters:
//   - data: the packet without the header.
func (z *zmbv) unpack(data []byte) ([]byte, error) {
	if !z.packed {
		if len(data) > len(z.data) {
			return nil, picture.Invalid("size of the packet")
		}
		return data, nil
	}
	n, _, err := z.stream.Continue(z.data, data)
	if err != nil {
		return nil, picture.Invalid(err.Error())
	}
	return z.data[:n], nil
}

// readBlocks makes the current picture from the previous picture. The result is false if the packet ends too early.
//
// Parameters:
//   - data: a vector for each block, and then the bits that change.
func (z *zmbv) readBlocks(data []byte) bool {
	size := z.pixelSize
	stride := z.Stream.Width * size
	vectors, bits := data, data[z.vectorSize:]
	for y := 0; y < z.Stream.Height; y += z.blockHeight {
		height := min(z.blockHeight, z.Stream.Height-y)
		for x := 0; x < stride; x += z.blockWidth * size {
			width := min(z.blockWidth*size, stride-x)
			changes := vectors[0]&1 != 0
			fromX, fromY := x+int(int8(vectors[0])>>1)*size, y+int(int8(vectors[1])>>1)
			vectors = vectors[2:]
			for i := range height {
				z.move(z.current[(y+i)*stride+x:][:width], fromX, fromY+i, stride)
			}
			if !changes {
				continue
			}
			if len(bits) < width*height {
				return false
			}
			for i := range height {
				row := z.current[(y+i)*stride+x:][:width]
				subtle.XORBytes(row, row, bits)
				bits = bits[width:]
			}
		}
	}
	return true
}

// move copies one row of a block from the previous picture. The pixels outside the picture are zero.
//
// Parameters:
//   - dst: the row.
//   - x, y: the position in the previous picture. The position x is in bytes.
//   - stride: the number of bytes in a row of the picture.
func (z *zmbv) move(dst []byte, x, y, stride int) {
	if y < 0 || y >= z.Stream.Height || x <= -len(dst) || x >= stride {
		clear(dst)
		return
	}
	src := z.previous[y*stride:][:stride]
	if x < 0 {
		clear(dst[:-x])
		dst, x = dst[-x:], 0
	}
	clear(dst[copy(dst, src[x:]):])
}
