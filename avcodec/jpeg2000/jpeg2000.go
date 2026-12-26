// JPEG 2000 decoder
// Copyright (c) 2007 Kamil Nowosad
// Copyright (c) 2013 Nicolas Bertrand <nicoinattendu@gmail.com>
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

// Ported to Go from libavcodec/jpeg2000dec.c in FFmpeg 9.1.

// Package jpeg2000 has the decoder for JPEG 2000, which also reads the fast code blocks of part 15 of the standard (HTJ2K).
//
// The decoder first reads all marker segments and the sizes of all code blocks. Then it decodes the code blocks at the same time,
// because they are independent. The last steps are the inverse wavelet transform and the color transform.
package jpeg2000

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	picture.Register(avcodec.Descriptor{
		Name: "jpeg2000", LongName: "JPEG 2000", Options: []string{"lowres", "threads", "flags", "bitexact"},
	}, newDecoder)
}

// A decoder decodes the packets of a stream. Each packet contains one picture.
type decoder struct {
	picture.Base
	codestream
	threads   picture.Threads
	reduction int  // The number of the highest resolution levels that the decoder ignores.
	isExact   bool // The result must be the same on all computers.
	palette   [256]uint32

	floats arena[float32] // The memory for the coefficients.
	values arena[int32]
}

// newDecoder makes a decoder. Refer to [picture.Register].
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
	d := &decoder{
		Base: picture.NewBase(stream), threads: picture.ReadThreads(options),
		isExact: options.Bool("bitexact", false) || avcodec.ReadFlags(options).Has(avcodec.FlagBitExact),
	}
	d.reduction = options.Int("lowres", 0, 0, mostLevels)
	return d, options.Err()
}

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	d.codestream = newCodestream(packet.Data)
	defer func() { d.codestream = codestream{} }()
	if err := d.findCodestream(); err != nil {
		return nil, err
	}
	if err := d.readHeaders(); err != nil {
		return nil, err
	}
	if d.aspect.Num != 0 && d.aspect.Den != 0 {
		d.Stream.SampleAspect = d.aspect
	}
	for i := range d.tiles {
		if err := d.buildTile(i); err != nil {
			return nil, err
		}
		if err := d.readPackets(&d.tiles[i]); err != nil {
			return nil, err
		}
	}
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	d.decodeTiles(f)
	if f.PixelFormat == avutil.PixelFormatPAL8 {
		copy(picture.Palette(f), d.palette[:])
	}
	return f, nil
}

// buildTile calculates the parts of a tile.
//
// Parameters:
//   - index: the number of the tile.
func (d *decoder) buildTile(index int) error {
	t := &d.tiles[index]
	if t.components == nil {
		return picture.Invalid("sequence of the tiles")
	}
	x, y := d.tileX+index%d.columns*d.tileWidth, d.tileY+index/d.columns*d.tileHeight
	t.area = area{
		max(x, d.image.left), min(x+d.tileWidth, d.image.right), max(y, d.image.top), min(y+d.tileHeight, d.image.bottom),
	}
	for i := range t.components {
		p, c, s := &t.components[i], &t.codings[i], d.scales[i]
		p.full = area{divideUp(t.left, s.x), divideUp(t.right, s.x), divideUp(t.top, s.y), divideUp(t.bottom, s.y)}
		p.area = p.full.reduce(d.reduction)
		if p.shift == 0 {
			p.shift = d.regionShifts[i]
		}
		if !c.isSet || d.isFast && (!d.isLossy && c.wavelet == waveletFloat || d.blocks != blocksFast && d.blocks != c.style>>6) {
			return picture.Invalid("coding parameters")
		}
		if err := p.build(c, &t.quantizers[i], d.depths[i]); err != nil {
			return err
		}
	}
	return nil
}

// An arena gives memory for the coefficients. All its memory is free again for the next picture.
type arena[T any] struct {
	parts [][]T
	used  int
}

// reset makes all memory free.
func (a *arena[T]) reset() { a.used = 0 }

// next returns memory in which all values are zero.
//
// Parameters:
//   - size: the number of values.
func (a *arena[T]) next(size int) []T {
	if a.used == len(a.parts) {
		a.parts = append(a.parts, nil)
	}
	part := &a.parts[a.used]
	a.used++
	if cap(*part) < size {
		*part = make([]T, size)
		return *part
	}
	*part = (*part)[:size]
	clear(*part)
	return *part
}
