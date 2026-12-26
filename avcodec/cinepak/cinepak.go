// Cinepak Video Decoder
// Copyright (C) 2003 The FFmpeg project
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

// Ported to Go from libavcodec/cinepak.c in FFmpeg 9.1.

// Package cinepak decodes Cinepak video.
package cinepak

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	picture.Register(avcodec.Descriptor{Name: "cinepak", LongName: "Cinepak"},
		func(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
			d := &decoder{Kept: picture.NewKept(stream), pixelSize: 3, extra: unknown}
			d.Blocks, d.Stream.PixelFormat = true, avutil.PixelFormatRGB24
			if stream.BitsPerCodedSample == 8 {
				d.pixelSize, d.Stream.PixelFormat = 1, avutil.PixelFormatPAL8
			}
			return d, nil
		})
}

// unknown is the number of bytes after the header before the decoder has a packet.
const unknown = -1

// pixel is a color, or the index of a color if the picture has a palette. An index is in all three components.
type pixel [3]byte

// codebook has square groups of four pixels.
type codebook [256][4]pixel

// strip is a part of a picture. The next picture can use the codebooks of the strip with the same number.
type strip struct {
	left, top, right, bottom int
	// A block has four groups of the detailed codebook, or one group of the coarse codebook with four times the size.
	detailed, coarse codebook
}

// decoder decodes a stream.
type decoder struct {
	picture.Kept
	pixelSize int
	extra     int // The number of bytes between the header and the strips. The files of Sega have such bytes.
	palette   [256]uint32
	strips    [32]strip
}

// headerSize is the size of the header of a packet, and stripSize is the size of the header of a strip.
const (
	headerSize = 10
	stripSize  = 12
)

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	r := bitio.NewBytes(packet.Data)
	if r.Left() < headerSize {
		return nil, picture.Invalid("size of the packet")
	}
	flags, size := r.Byte(), int(r.Big24())
	r.Skip(4) // The size of the picture.
	count := int(r.Big16())
	hasPalette := d.pixelSize == 1
	if count == 0 && (!hasPalette || packet.SideData.Get(avcodec.SidePalette) == nil) {
		return nil, nil // There is no change.
	}
	if err := d.check(packet.Data, size, count); err != nil {
		return nil, err
	}
	f, err := d.Previous()
	if err != nil {
		return nil, err
	}
	r.Skip(d.extra)
	f.Key = false
	_ = d.readStrips(f, flags, min(count, len(d.strips)), &r) // As in FFmpeg, the user gets the part before an error.
	if hasPalette {
		picture.UpdatePalette(&d.palette, packet)
		copy(picture.Palette(f), d.palette[:])
	}
	return d.Show()
}

// check examines the header of a packet. In the first packet, the function finds the bytes after the header.
//
// Parameters:
//   - data: the packet.
//   - size: the size of the packet from its header.
//   - count: the number of strips.
func (d *decoder) check(data []byte, size, count int) error {
	const leastPercentage = 5 // From the usual value of the option discard_damaged_percentage.
	if len(data) < size*leastPercentage/100 {
		return picture.Invalid("size of the packet")
	}
	if d.extra == unknown {
		if size == 0 {
			return picture.Unsupported("packet without a size")
		}
		d.extra = 0
		if len(data)%size != 0 {
			d.extra = 2
			if len(data) >= 16 && string(data[headerSize:16]) == "\xFE\x00\x00\x06\x00\x00" {
				d.extra = 6
			}
		}
	}
	start := headerSize + d.extra
	if len(data) < start+count*stripSize {
		return picture.Invalid("number of strips")
	}
	if count > 0 {
		r := bitio.NewBytes(data[start+1:])
		if first := int(r.Big24()); first < stripSize || first > size {
			return picture.Invalid("size of a strip")
		}
	}
	return nil
}

// readStrips changes a picture.
//
// Parameters:
//   - f: the previous picture.
//   - flags: the flags of the packet. If the lowest bit is zero, a strip starts with the codebooks of the strip before it.
//   - count: the number of strips.
//   - r: the strips.
func (d *decoder) readStrips(f *avutil.Frame, flags byte, count int, r *bitio.Bytes) error {
	const independent = 0x10 // The kind of a strip that does not use the previous picture.
	bottom := 0
	for i := range count {
		if r.Left() < stripSize {
			return picture.Invalid("size of the packet")
		}
		s := &d.strips[i]
		if r.Byte() == independent {
			f.Key = true
		}
		size := int(r.Big24()) - stripSize
		s.top, s.left, s.bottom, s.right = int(r.Big16()), int(r.Big16()), int(r.Big16()), int(r.Big16())
		if s.top == 0 { // The bottom is relative to the previous strip.
			s.top, s.bottom = bottom, (bottom+s.bottom)&0xFFFF
		}
		if size < 0 {
			return picture.Invalid("size of a strip")
		}
		if i > 0 && flags&1 == 0 {
			s.detailed, s.coarse = d.strips[i-1].detailed, d.strips[i-1].coarse
		}
		chunks := bitio.NewBytes(r.Next(size))
		if err := d.readChunks(f, s, &chunks); err != nil {
			return err
		}
		bottom = s.bottom
	}
	return nil
}

// These flags are in the kind of a chunk. For the vectors, the second flag has a different meaning.
const (
	isPartial  = 0x01 // The chunk has a bit for each group, which tells if the group changes.
	isCoarse   = 0x02
	isGray     = 0x04
	allCoarse  = 0x02
	codebooks  = 0x20
	vectors    = 0x30
	lastVector = 0x32
)

// readChunks reads the parts of a strip: the changes of its codebooks, and then its blocks.
//
// Parameters:
//   - f: the picture.
//   - s: the strip.
//   - r: the parts.
func (d *decoder) readChunks(f *avutil.Frame, s *strip, r *bitio.Bytes) error {
	if s.right > (f.Width+3)&^3 || s.bottom > (f.Height+3)&^3 || s.left >= s.right || s.top >= s.bottom {
		return picture.Invalid("position of a strip")
	}
	for r.Left() >= 4 {
		kind := r.Byte()
		size := int(r.Big24()) - 4
		if size < 0 {
			return picture.Invalid("size of a chunk")
		}
		chunk := bitReader{Bytes: bitio.NewBytes(r.Next(size))}
		switch {
		case kind >= vectors && kind <= lastVector:
			return d.readBlocks(f, s, kind, &chunk)
		case kind&^(isPartial|isCoarse|isGray) != codebooks:
		case kind&isCoarse != 0:
			s.coarse.read(kind, &chunk)
		default:
			s.detailed.read(kind, &chunk)
		}
	}
	return picture.Invalid("strip without blocks")
}

// bitReader reads bytes and flags. The flags are in groups of 32 bits, which come before the bytes that they control.
type bitReader struct {
	bitio.Bytes
	flags uint32
	mask  uint32 // The bit of the last flag.
}

// flag reads a flag. The result ok is false at the end of the data.
func (b *bitReader) flag() (value, ok bool) {
	if b.mask >>= 1; b.mask == 0 {
		if b.Left() < 4 {
			return false, false
		}
		b.flags, b.mask = b.Big32(), 1<<31
	}
	return b.flags&b.mask != 0, true
}

// read changes the groups of a codebook.
//
// Parameters:
//   - kind: the kind of the chunk.
//   - r: the groups.
func (c *codebook) read(kind byte, r *bitReader) {
	size := 6
	if kind&isGray != 0 {
		size = 4
	}
	for i := range c {
		if kind&isPartial != 0 {
			changes, ok := r.flag()
			if !ok {
				return
			}
			if !changes {
				continue
			}
		}
		values := r.Next(size)
		if len(values) < size {
			return
		}
		for j, luma := range values[:4] {
			c[i][j] = pixel{luma, luma, luma}
		}
		if size == 4 {
			continue
		}
		u, v := int(int8(values[4])), int(int8(values[5]))
		for j, luma := range values[:4] {
			y := int(luma)
			c[i][j] = pixel{limit(y + 2*v), limit(y - u/2 - v), limit(y + 2*u)}
		}
	}
}

// limit limits a value to a byte.
//
// Parameters:
//   - v: the value.
func limit(v int) byte { return byte(min(max(v, 0), 255)) }

// readBlocks reads the blocks of a strip.
//
// Parameters:
//   - f: the picture.
//   - s: the strip.
//   - kind: the kind of the chunk.
//   - r: the indexes in the codebooks.
func (d *decoder) readBlocks(f *avutil.Frame, s *strip, kind byte, r *bitReader) error {
	const size = picture.BlockSize
	missing := picture.Invalid("size of the blocks")
	var rows [size][]byte
	for y := s.top; y < s.bottom; y += size {
		for i := range rows {
			// The rows below the picture go into its last row, but the pixels of this row must stay.
			rows[i] = f.Data[0][max(min(y+i, f.Height-1), y)*f.Linesize[0]:]
		}
		for x := s.left; x < s.right; x += size {
			at := x * d.pixelSize
			if kind&isPartial != 0 {
				changes, ok := r.flag()
				if !ok {
					return missing
				}
				if !changes {
					continue
				}
			}
			if kind&allCoarse == 0 {
				isDetailed, ok := r.flag()
				if !ok {
					return missing
				}
				if isDetailed {
					indexes := r.Next(4)
					if len(indexes) < 4 {
						return missing
					}
					d.putGroups(&rows, at, &s.detailed, [4]byte(indexes))
					continue
				}
			}
			if r.Left() < 1 {
				return missing
			}
			d.putCoarse(&rows, at, &s.coarse[r.Byte()])
		}
	}
	return nil
}

// putGroups writes a block with four groups. The last row is the first, because more than one row can be the last row of the
// picture. This row then has the pixels of the first of these rows.
//
// Parameters:
//   - rows: the rows of the picture.
//   - at: the position of the block in bytes.
//   - from: the codebook.
//   - indexes: the groups, from left to right and from top to bottom.
func (d *decoder) putGroups(rows *[picture.BlockSize][]byte, at int, from *codebook, indexes [4]byte) {
	for y := picture.BlockSize - 1; y >= 0; y-- {
		left, right := &from[indexes[y&2]], &from[indexes[y&2+1]]
		first := y & 1 * 2
		d.putRow(rows[y][at:], left[first], left[first+1], right[first], right[first+1])
	}
}

// putCoarse writes a block with one group.
//
// Parameters:
//   - rows, at: refer to [decoder.putGroups].
//   - group: the group.
func (d *decoder) putCoarse(rows *[picture.BlockSize][]byte, at int, group *[4]pixel) {
	for y := picture.BlockSize - 1; y >= 0; y-- {
		left, right := group[y&2], group[y&2+1]
		d.putRow(rows[y][at:], left, left, right, right)
	}
}

// putRow writes one row of a block.
//
// Parameters:
//   - dst: the picture.
//   - a, b, c, e: the pixels.
func (d *decoder) putRow(dst []byte, a, b, c, e pixel) {
	if d.pixelSize == 1 {
		*(*[4]byte)(dst) = [4]byte{a[0], b[0], c[0], e[0]}
		return
	}
	*(*[12]byte)(dst) = [12]byte{a[0], a[1], a[2], b[0], b[1], b[2], c[0], c[1], c[2], e[0], e[1], e[2]}
}
