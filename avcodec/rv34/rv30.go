// RealVideo 3
// Copyright (c) 2007 Konstantin Shishkov
// copyright (c) 2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/rv30.c and libavcodec/rv30data.h and libavcodec/rv30dsp.c in FFmpeg 9.1.

package rv34

import (
	_ "embed"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	register("rv30", "RealVideo 3.0", func(d *decoder) error {
		header := d.Stream.Extradata
		if len(header) < 2 {
			return picture.Invalid("size of the header of the stream")
		}
		d.isOld, d.taps, d.bias = true, &thirdTaps, &flatBias
		d.meansOld, d.meansNext = &oldMeans, &oldMeans
		d.variant = &old{width: d.Stream.Width, height: d.Stream.Height, sizeCount: int(header[1] & 7), sizes: header[min(8, len(header)):]}
		return nil
	})
}

// old is the [variant] for RealVideo 3.
type old struct {
	width, height int    // The usual size of the pictures.
	sizeCount     int    // The number of other sizes.
	sizes         []byte // Each size has the width and the height in units of 4 pixels.
}

// thirdTaps has the filters for a third and two thirds of a pixel.
var thirdTaps = [4]blocks.Taps{1: {0, -8, 96, 48, -8, 0}, 2: {0, -8, 48, 96, -8, 0}}

// flatBias rounds each chroma pixel to the nearest value.
var flatBias = [4][4]int{{32, 32, 32, 32}, {32, 32, 32, 32}, {32, 32, 32, 32}, {32, 32, 32, 32}}

// oldMeans has the quantizer of the mean values for each quantizer of a macroblock.
var oldMeans = [32]uint8{
	0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 22, 22, 23, 23, 23, 24, 24, 25, 25,
}

// errHeader shows that the header of a slice is not correct.
var errHeader = picture.Invalid("header of a slice")

// readHeader implements [variant].
func (o *old) readHeader(_ *decoder, r *bitio.Reader) (slice, error) {
	if r.Bits(3) != 0 {
		return slice{}, errHeader
	}
	s := slice{picture: pictureType(r), width: o.width, height: o.height}
	if r.Flag() {
		return s, errHeader
	}
	s.quantizer = int(r.Bits(5))
	r.Skip(1)
	s.time = int(r.Bits(13))
	if size := int(r.Bits(max(bits.Len(uint(o.sizeCount)), 1))); size != 0 {
		if size > o.sizeCount || len(o.sizes) < 2*size {
			return s, picture.Invalid("number of the size")
		}
		s.width, s.height = int(o.sizes[2*size-2])<<2, int(o.sizes[2*size-1])<<2
	}
	s.start = readStart(r, (s.width+15)>>4*((s.height+15)>>4))
	r.Skip(1)
	return s, nil
}

// pictureType reads the type of a picture.
//
// Parameters:
//   - r: the data.
func pictureType(r *bitio.Reader) avutil.PictureType {
	return [4]avutil.PictureType{avutil.PictureI, avutil.PictureI, avutil.PictureP, avutil.PictureB}[r.Bits(2)]
}

// modeTables has the tables for the prediction modes of the two codecs. Refer to [old.readModes] and [newModeCodes].
//
//go:embed modes.bin
var modeTables []byte

// These are the sizes of the tables for RealVideo 3.
const (
	modePairs  = 81
	modeRanks  = 9
	modeStates = 10 // A neighbor has one of 9 modes, or it is not available.
)

// readModes implements [variant].
func (*old) readModes(d *decoder, at int) error {
	// The first table has the ranks of two modes for each code. The second table has the mode for the neighbors and the rank.
	ranks, table := modeTables[:2*modePairs], modeTables[2*modePairs:]
	for range 4 {
		for x := 0; x < 4; x += 2 {
			code := d.r.Interleaved()
			if code >= modePairs {
				return errMode
			}
			for i, rank := range ranks[2*code:][:2] {
				here := at + x + i
				above, left := int(d.modes[here-d.modeStride])+1, int(d.modes[here-1])+1
				mode := table[(above*modeStates+left)*modeRanks+int(rank)]
				if d.modes[here] = int8(mode); mode == modeRanks {
					return errMode
				}
			}
		}
		at += d.modeStride
	}
	return nil
}

// readKind implements [variant].
func (*old) readKind(d *decoder) (kind, error) {
	code := d.r.Interleaved()
	if code >= 6 {
		code -= 6 // The quantizer changes, but the change is not known.
	}
	kinds := &[6]kind{kindSkipped, kindWhole, kindQuarters, kindCount, kindIntra4, kindIntra16}
	if d.picture == avutil.PictureB {
		kinds = &[6]kind{kindSkipped, kindDirect, kindForward, kindBackward, kindIntra4, kindIntra16}
	}
	if code >= uint32(len(kinds)) || kinds[code] == kindCount {
		return 0, errKind
	}
	return kinds[code], nil
}

// split implements [variant].
func (*old) split(v vector) motion {
	const large = 1 << 16 // This makes all numbers positive.
	divide := func(v int) (whole, part int) { return (v+3*large)/3 - large, (v + 3*large) % 3 }
	var m motion
	m.luma.x, m.lumaPart.x = divide(int(v.x))
	m.luma.y, m.lumaPart.y = divide(int(v.y))
	m.chroma.x, m.chromaPart.x = divide(int(v.x) / 2)
	m.chroma.y, m.chromaPart.y = divide(int(v.y) / 2)
	eighths := [3]int{0, 3, 5} // The nearest eighth for each third.
	m.chromaPart = point{eighths[m.chromaPart.x], eighths[m.chromaPart.y]}
	return m
}

// moveBoth implements [variant]. In contrast to RealVideo 4, there is no limit for the values between the two filters.
func (*old) moveBoth(_ *decoder, dst, src []byte, stride, size int, part point) {
	const extra = 3
	taps := [3][4]int32{{}, {-1, 12, 6, -1}, {-1, 6, 12, -1}}
	across, along := &taps[part.x], &taps[part.y]
	if part == (point{2, 2}) {
		across, along = &[4]int32{0, 6, 9, 1}, &[4]int32{0, 6, 9, 1}
	}
	var sums [(macroblockSize + extra) * macroblockSize]int32
	for y := range size + extra {
		in, out := src[(y+1)*stride+1:][:size+extra], sums[y*size:][:size]
		for x := range out {
			out[x] = across[0]*int32(in[x]) + across[1]*int32(in[x+1]) + across[2]*int32(in[x+2]) + across[3]*int32(in[x+3])
		}
	}
	for y := range size {
		a, b, c, d := sums[y*size:][:size], sums[(y+1)*size:][:size], sums[(y+2)*size:][:size], sums[(y+3)*size:][:size]
		out := dst[y*stride:][:size]
		for x := range out {
			sum := along[0]*a[x] + along[1]*b[x] + along[2]*c[x] + along[3]*d[x]
			out[x] = pixels.ClipUint8(int(sum+128) >> 8)
		}
	}
}

// oldLimits has the largest change that the loop filter makes for each quantizer.
var oldLimits = [32]int{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 2, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 4, 5, 5, 5}

// smoothOld applies the loop filter to 4 positions at an edge.
//
// Parameters:
//   - pix: the plane.
//   - at: the first pixel after the edge.
//   - step: the distance between two pixels across the edge.
//   - stride: the distance between two positions.
//   - limit: the largest change.
func smoothOld(pix []byte, at, step, stride, limit int) {
	for range 4 {
		a, b, c, d := int(pix[at-2*step]), int(pix[at-step]), int(pix[at]), int(pix[at+step])
		change := min(max((a-d-(b-c)*4)>>3, -limit), limit)
		pix[at-step], pix[at] = pixels.ClipUint8(b+change), pixels.ClipUint8(c-change)
		at += stride
	}
}

// filterRow implements [variant].
func (*old) filterRow(d *decoder, y int) {
	first := y * d.mbWidth
	for i := first; i < first+d.mbWidth; i++ {
		t := kindTraits[d.current.kinds[i]]
		if t&hasStrongFilter != 0 {
			d.edges[i] = 0xffff
		}
		if t&isIntra != 0 {
			d.chromaPatterns[i] = 0xff
		}
	}
	// The filter changes all edges between columns before the edges between rows.
	for down := range 2 {
		for x := range d.mbWidth {
			d.filterOld(x, y, down)
		}
	}
}

// filterOld filters the edges of a macroblock in one direction.
//
// Parameters:
//   - x, y: the position of the macroblock.
//   - down: 0 for the edges between columns, and 1 for the edges between rows.
func (d *decoder) filterOld(x, y, down int) {
	at := y*d.mbWidth + x
	limit, isFirst := oldLimits[d.current.quantizers[at]], x == 0
	previous := at - 1 // The macroblock on the other side of the first edge.
	if down == 1 {
		previous, isFirst = at-d.mbWidth, y == 0
	}

	// filter filters a plane. The macroblock has a square of blocks, and a pattern has a bit for each block that needs the filter at
	// its two sides. The pattern after is for the block after the edge. It is almost always the same as current.
	filter := func(plane, blocks int, after, current, before uint16, limitBefore int) {
		p := &d.current.planes[plane]
		step, stride, toBlock := 1, p.Stride, 1
		if down == 1 {
			step, stride, toBlock = p.Stride, 1, blocks
		}
		start := 4 * blocks * (y*p.Stride + x)
		for n := range blocks * blocks {
			column, row := n%blocks, n/blocks
			index := column
			if down == 1 {
				index = row
			}
			if index == 0 && isFirst {
				continue
			}
			most := 0
			switch {
			case after>>n&1 != 0:
				most = limit
			case index == 0:
				if before>>(n+(blocks-1)*toBlock)&1 != 0 {
					most = limitBefore
				}
			case current>>(n-toBlock)&1 != 0:
				most = limit
			}
			if most != 0 {
				smoothOld(p.Pix, start+4*(row*p.Stride+column), step, stride, most)
			}
		}
	}
	var edges uint16
	var pattern uint8
	limitBefore := 0
	if !isFirst {
		edges, pattern, limitBefore = d.edges[previous], d.chromaPatterns[previous], oldLimits[d.current.quantizers[previous]]
	}
	filter(0, 4, d.edges[at], d.edges[at], edges, limitBefore)
	for plane := 1; plane < 3; plane++ {
		shift := 4 * (plane - 1)
		current := uint16(d.chromaPatterns[at] >> shift)
		after := current
		if down == 1 {
			after = uint16(d.chromaPatterns[at]) // As in FFmpeg, the two planes use the pattern of the first one here.
		}
		filter(plane, 2, after, current, uint16(pattern>>shift), limitBefore)
	}
}
