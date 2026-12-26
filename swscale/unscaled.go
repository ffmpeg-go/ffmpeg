// conversions that do not change the size
// Copyright (C) 2001-2012 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswscale/swscale_unscaled.c and libswscale/rgb2rgb_template.c in FFmpeg 9.1.

package swscale

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// unscaled selects a direct conversion for a picture that keeps its size. If there is none, it returns nil, and a
// [scaler] is necessary.
//
// Parameters:
//   - s: the decisions for the scaler.
//   - sameSize: true if the source and the output have the same size.
func (j *job) unscaled(s *scalerSetup, sameSize bool) step {
	src, dst := s.src, s.dst
	if !j.keepsPositions(src, dst, sameSize) {
		return nil
	}
	sameRange := j.src.full == j.dst.full || dst.isAnyRGB()
	if j.options.AlphaBlend != AlphaIgnore && src.hasAlpha() && sameRange {
		if f, ok := src.withoutAlpha(); ok && f == dst.PixelFormat {
			return blendStep(src, dst, j.options.AlphaBlend)
		}
	}
	if !sameRange && !src.isFloat() && !dst.isFloat() && !src.isBayer() {
		return nil
	}
	toYUV := func() *rgbToYUV { return newRGBToYUV(j.dst.matrix) }
	toRGB := func() *yuvToRGB { return newYUVToRGB(j.src.matrix, j.src.full, j.adjust, dst, !src.hasAlpha()) }
	flags := j.options.Flags
	switch {
	case src.PixelFormat == dst.PixelFormat:
		return copyStep(src)
	case src.isBayer() && !src.differsInOrder(dst):
		return bayerFor(src, dst, toYUV())
	case src.readsPalette() && (byteRGB[dst.PixelFormat] || dst.PixelFormat == avutil.PixelFormatGBRP || dst.PixelFormat == avutil.PixelFormatGBRAP):
		return &paletteStep{dst: dst}
	case src.PixelFormat == avutil.PixelFormatGRAY8 && dst.PixelFormat == avutil.PixelFormatGRAYF32LE:
		return grayToFloat()
	case src.PixelFormat == avutil.PixelFormatGRAYF32LE && dst.PixelFormat == avutil.PixelFormatGRAY8:
		return rowStep(floatToGray)
	case src.PixelFormat == avutil.PixelFormatBGR24 && flags&AccurateRounding == 0 && s.dstWidth&1 == 0 &&
		(dst.PixelFormat == avutil.PixelFormatYUV420P || dst.PixelFormat == avutil.PixelFormatYUVA420P):
		return withOpaqueAlpha(dst, halfStep(toYUV(), readBGR24))
	case src.PixelFormat == avutil.PixelFormatYUV410P && flags&BitExact == 0 && s.dstHeight&3 == 0 &&
		(dst.PixelFormat == avutil.PixelFormatYUV420P || dst.PixelFormat == avutil.PixelFormatYUVA420P):
		return withOpaqueAlpha(dst, doubleChromaStep())
	case joinedPairs.has(src, dst):
		return newJoiner(src, dst)
	}
	if c := planarFor(src, dst, j.src.full, j.options.Dither); c != nil {
		return c
	}
	if src.differsInOrder(dst) {
		return swapStep(src)
	}
	if c := moverFor(src, dst, flags); c != nil {
		return c
	}
	return fastRGBFor(src, dst, &j.options, s.dstHeight, toRGB)
}

// swapStep makes a step that changes the order of the bytes in all words.
//
// Parameters:
//   - f: the format of the source.
func swapStep(f format) step {
	size := 2
	if f.is32Bit() {
		size = 4
	}
	return &simpleStep{1, func(dst, src *picture, y, height int) {
		sizes, err := avutil.ImageLinesizes(f.PixelFormat, dst.width)
		if err != nil {
			panic(err) // The frame has a valid size.
		}
		for i := range f.Planes() {
			for line := y; line < y+height; line++ {
				swapWords(dst.row(i, line), src.row(i, line), size, sizes[i]/size)
			}
		}
	}}
}

// paletteStep replaces each byte with a color.
type paletteStep struct {
	dst    format
	colors [4][256]uint8
}

func (p *paletteStep) start(src *picture) {
	for i := range 256 {
		p.colors[0][i], p.colors[1][i], p.colors[2][i], p.colors[3][i] = paletteEntry(src.PixelFormat, src.data[1], i)
	}
}
func (p *paletteStep) alignment() int { return 1 }
func (p *paletteStep) serial() bool   { return false }

func (p *paletteStep) run(_ int, dst, src *picture, y, height int) {
	for ; height > 0; y, height = y+1, height-1 {
		row := src.row(0, y)[:src.width]
		for i := range p.dst.Components {
			c, table := p.dst.Component[i], &p.colors[i]
			out := dst.row(c.Plane, y)[c.Offset:]
			for x, v := range row {
				out[x*c.Step] = table[v]
			}
		}
	}
}

// grayToFloat makes a step that converts bytes to floating-point values from 0 to 1.
func grayToFloat() step {
	table := [256]uint32{}
	for i := range table {
		table[i] = math.Float32bits(float32(i) * (float32(1) / 255))
	}
	return rowStep(func(dst, src []byte, width int) {
		for i, v := range src[:width] {
			binary.LittleEndian.PutUint32(dst[4*i:], table[v])
		}
	})
}

// floatToGray converts a row of floating-point values to bytes.
//
// Parameters:
//   - dst, src: the rows.
//   - width: the number of pixels.
func floatToGray(dst, src []byte, width int) {
	for i := range width {
		v := float32(255 * math.Float32frombits(binary.LittleEndian.Uint32(src[4*i:])))
		if !(v > 0) {
			v = 0
		}
		dst[i] = byte(math.RoundToEven(float64(min(v, 255))))
	}
}

// readBGR24 makes a reader for [halfStep].
//
// Parameters:
//   - src: the source.
func readBGR24(src *picture) func(row []uint16, y int) {
	return func(row []uint16, y int) {
		in := src.row(0, y)[:len(row)]
		for i := 0; i+3 <= len(in); i += 3 {
			row[i], row[i+1], row[i+2] = uint16(in[i+2]), uint16(in[i+1]), uint16(in[i])
		}
	}
}

// opaqueAlpha adds an opaque alpha plane to the output of a step.
type opaqueAlpha struct{ step }

// withOpaqueAlpha adds [opaqueAlpha] to a step if it is necessary.
//
// Parameters:
//   - dst: the output format.
//   - s: the step.
func withOpaqueAlpha(dst format, s step) step {
	if dst.has(avutil.PixelAlpha) {
		return opaqueAlpha{s}
	}
	return s
}

func (o opaqueAlpha) run(worker int, dst, src *picture, y, height int) {
	o.step.run(worker, dst, src, y, height)
	for line := y; line < y+height; line++ {
		row := dst.row(3, line)[:dst.width]
		for i := range row {
			row[i] = 255
		}
	}
}

// doubleChromaStep makes a step from YUV410P to YUV420P. It makes two chroma samples from each one in the two
// directions.
func doubleChromaStep() step {
	return &simpleStep{2, func(dst, src *picture, y, height int) {
		avutil.CopyRows(dst.row(0, y), src.row(0, y), dst.stride[0], src.stride[0], src.width, height)
		width, rows := ceilShift(src.width, 2), ceilShift(src.height, 2)
		for line := y / 2; line < (y+height)/2; line++ {
			near := line / 2
			far := min(max(near-1+line&1*2, 0), rows-1)
			for plane := 1; plane <= 2; plane++ {
				doubleRow(dst.row(plane, line)[:ceilShift(dst.width, 1)], src.row(plane, near)[:width], src.row(plane, far)[:width])
			}
		}
	}}
}

// doubleRow makes two samples from each sample.
//
// Parameters:
//   - dst: the output row.
//   - near: the source row that is nearest to the output row. It has the weight 3.
//   - far: the source row on the other side of the output row. It has the weight 1.
func doubleRow(dst, near, far []byte) {
	mean := func(a, b byte) byte { return byte((3*int(a) + int(b)) >> 2) }
	last := len(near) - 1
	for i := range dst {
		// The two samples come from opposite sides of the output sample.
		a := i / 2
		b := min(max(a-1+i&1*2, 0), last)
		dst[i] = mean(near[a], far[b])
	}
}

// joinedPairs has the conversions that calculate the mean of chroma samples.
var joinedPairs = newPairs("yuyv422 uyvy422 > yuv420p yuva420p; nv24 nv42 > yuv420p")

// joiner is a [mover] that joins chroma samples to get YUV420P.
type joiner struct {
	mover
	chroma  [2]layout
	columns int // The number of columns to join: 1 or 2.
}

// newJoiner makes the step.
//
// Parameters:
//   - src, dst: the formats.
func newJoiner(src, dst format) *joiner {
	j := &joiner{mover: *newMover(src, dst), chroma: [2]layout{src.layoutOf(1), src.layoutOf(2)}, columns: 2 - src.ChromaShiftX}
	kept := j.moves[:0]
	for _, m := range j.moves {
		if m.to.plane == 0 || m.to.plane == 3 {
			kept = append(kept, m)
		}
	}
	j.moves = kept
	return j
}

func (j *joiner) run(worker int, dst, src *picture, y, height int) {
	j.mover.run(worker, dst, src, y, height)
	for line := y / 2; line < ceilShift(y+height, 1); line++ {
		for i, c := range j.chroma {
			out := dst.row(1+i, line)[:ceilShift(dst.width, 1)]
			first := src.row(c.plane, 2*line)[c.offset:]
			second := src.row(c.plane, min(2*line+1, src.height-1))[c.offset:]
			if j.columns == 1 {
				for x := range out {
					out[x] = byte((int(first[x*c.step]) + int(second[x*c.step]) + 1) >> 1)
				}
				continue
			}
			for x := range out {
				a, b := 2*x*c.step, min(2*x+1, src.width-1)*c.step
				out[x] = byte((int(first[a]) + int(first[b]) + int(second[a]) + int(second[b])) >> 2)
			}
		}
	}
}
