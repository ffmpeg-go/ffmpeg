// Motion compensation for H.264
// Copyright (c) 2003-2010 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264qpel_template.c, h264chroma_template.c, h264dsp_template.c and videodsp_template.c in FFmpeg 9.1.

package h264

import "github.com/avsuite-go/ffmpeg/avcodec/intra"

// block is a rectangle of samples in a plane or in a temporary buffer.
type block[P intra.Sample] struct {
	pix    []P // The samples, from the first one of the block.
	stride int // The distance between two rows.
}

// next returns the block that starts at a different sample.
//
// Parameters:
//   - x, y: the distance to the sample. It is not negative.
func (b block[P]) next(x, y int) block[P] { return block[P]{b.pix[y*b.stride+x:], b.stride} }

// The functions for the motion have the same parameters:
//   - dst: the output.
//   - src: the input. For a filter with six taps, it starts two samples before the block, in the direction of the
//     filter.
//   - width, height: the size of the output.
//   - most: the largest value of a sample.

// copyBlock copies samples.
func copyBlock[P intra.Sample](dst, src block[P], width, height int) {
	for y := range height {
		copy(dst.pix[y*dst.stride:y*dst.stride+width], src.pix[y*src.stride:])
	}
}

// tap6 is the filter for the samples in the middle between two samples.
//
// Parameters:
//   - a to f: six samples in one line.
func tap6(a, b, c, d, e, f int32) int32 { return (c+d)*20 - (b+e)*5 + a + f }

// halfHorizontal calculates the samples between two columns.
func halfHorizontal[P intra.Sample](dst, src block[P], width, height int, most int32) {
	for y := range height {
		in := src.pix[y*src.stride : y*src.stride+width+5]
		out := dst.pix[y*dst.stride : y*dst.stride+width]
		a, b, c, d, e := int32(in[0]), int32(in[1]), int32(in[2]), int32(in[3]), int32(in[4])
		in = in[5:]
		for x := range out {
			f := int32(in[x])
			out[x] = P(intra.Clip((tap6(a, b, c, d, e, f)+16)>>5, most))
			a, b, c, d, e = b, c, d, e, f
		}
	}
}

// halfVertical calculates the samples between two rows.
func halfVertical[P intra.Sample](dst, src block[P], width, height int, most int32) {
	row := func(y int) []P { return src.pix[y*src.stride : y*src.stride+width] }
	a, b, c, d, e := row(0), row(1), row(2), row(3), row(4)
	for y := range height {
		f := row(y + 5)
		out := dst.pix[y*dst.stride : y*dst.stride+width]
		for x := range out {
			v := tap6(int32(a[x]), int32(b[x]), int32(c[x]), int32(d[x]), int32(e[x]), int32(f[x]))
			out[x] = P(intra.Clip((v+16)>>5, most))
		}
		a, b, c, d, e = b, c, d, e, f
	}
}

// halfBoth calculates the samples between two columns and two rows. The input starts two samples before the block in
// the two directions.
func halfBoth[P intra.Sample](dst, src block[P], width, height int, most int32) {
	var middle [21 * 16]int32
	for y := range height + 5 {
		in := src.pix[y*src.stride : y*src.stride+width+5]
		out := middle[16*y : 16*y+width]
		a, b, c, d, e := int32(in[0]), int32(in[1]), int32(in[2]), int32(in[3]), int32(in[4])
		in = in[5:]
		for x := range out {
			f := int32(in[x])
			out[x] = tap6(a, b, c, d, e, f)
			a, b, c, d, e = b, c, d, e, f
		}
	}
	for y := range height {
		in := middle[16*y : 16*y+80+width]
		out := dst.pix[y*dst.stride : y*dst.stride+width]
		for x := range out {
			v := tap6(in[x], in[x+16], in[x+32], in[x+48], in[x+64], in[x+80])
			out[x] = P(intra.Clip((v+512)>>10, most))
		}
	}
}

// meanBlock writes the mean of the output and one more block.
func meanBlock[P intra.Sample](dst, src block[P], width, height int) {
	for y := range height {
		in := src.pix[y*src.stride : y*src.stride+width]
		out := dst.pix[y*dst.stride : y*dst.stride+width]
		for x := range out {
			out[x] = intra.Smooth2(out[x], in[x])
		}
	}
}

// moveChroma calculates samples between two columns and two rows as a weighted mean of four samples.
//
// Parameters:
//   - x, y: the position between the samples, in eighths.
func moveChroma[P intra.Sample](dst, src block[P], width, height, x, y int) {
	a, b, c, d := uint32((8-x)*(8-y)), uint32(x*(8-y)), uint32((8-x)*y), uint32(x*y)
	switch {
	case d != 0:
		for i := range height {
			in := src.pix[i*src.stride : i*src.stride+width+1]
			below := src.pix[(i+1)*src.stride : (i+1)*src.stride+width+1]
			out := dst.pix[i*dst.stride : i*dst.stride+width]
			for j := range out {
				out[j] = P((a*uint32(in[j]) + b*uint32(in[j+1]) + c*uint32(below[j]) + d*uint32(below[j+1]) + 32) >> 6)
			}
		}
	case b+c != 0:
		// The weight of two of the samples is zero.
		step := 1
		if c != 0 {
			step = src.stride
		}
		for i := range height {
			in := src.pix[i*src.stride : i*src.stride+width]
			other := src.pix[i*src.stride+step : i*src.stride+step+width]
			out := dst.pix[i*dst.stride : i*dst.stride+width]
			for j := range out {
				out[j] = P((a*uint32(in[j]) + (b+c)*uint32(other[j]) + 32) >> 6)
			}
		}
	default:
		copyBlock(dst, src, width, height)
	}
}

// weight is the scale and the offset for the prediction from one reference.
type weight struct {
	scale, offset int16
}

// weighting is a weighted prediction from one or two references.
type weighting struct {
	scales [2]int32 // The scales of the output and of the other block.
	offset int32    // The offset before the shift. It includes the part that rounds the result.
	shift  uint
}

// scaleOne returns the weighted prediction from one reference.
//
// Parameters:
//   - shift: the number of fraction bits in the scale.
//   - scale, offset: the weight. The offset is for the depth of the samples.
func scaleOne(shift uint, scale, offset int32) weighting {
	return weighting{[2]int32{scale, 0}, offset<<shift + 1<<shift>>1, shift}
}

// scaleTwo returns the weighted prediction from two references.
//
// Parameters:
//   - shift: the number of fraction bits in the scales.
//   - scales: the scales of the output and of the other block.
//   - offset: the sum of the two offsets, for the depth of the samples.
func scaleTwo(shift uint, scales [2]int32, offset int32) weighting {
	return weighting{scales, ((offset + 1) | 1) << shift, shift + 1}
}

// weighBlock writes the weighted sum of the output and one more block.
//
// Parameters:
//   - w: the weights.
//   - most: the largest sample.
func weighBlock[P intra.Sample](dst, src block[P], width, height int, w weighting, most int32) {
	for y := range height {
		in := src.pix[y*src.stride : y*src.stride+width]
		out := dst.pix[y*dst.stride : y*dst.stride+width]
		for x := range out {
			out[x] = P(intra.Clip((int32(out[x])*w.scales[0]+int32(in[x])*w.scales[1]+w.offset)>>w.shift, most))
		}
	}
}

// extend copies a block that is partly outside a plane. The nearest samples of the plane replace the samples that do
// not exist.
//
// Parameters:
//   - dst: the output.
//   - plane: the plane, from its first sample.
//   - x, y: the position of the block in the plane.
//   - width, height: the size of the block.
//   - planeWidth, planeHeight: the size of the plane.
func extend[P intra.Sample](dst, plane block[P], x, y, width, height, planeWidth, planeHeight int) {
	left := min(max(-x, 0), width)                    // The number of samples before the plane.
	inside := min(max(planeWidth-x, 0), width) - left // The number of samples in the plane.
	for i := range height {
		line := min(max(y+i, 0), planeHeight-1) * plane.stride
		in := plane.pix[line : line+planeWidth]
		out := dst.pix[i*dst.stride : i*dst.stride+width]
		if inside <= 0 {
			intra.Fill(out, 0, 0, width, 1, in[min(max(x, 0), planeWidth-1)])
			continue
		}
		intra.Fill(out, 0, 0, left, 1, in[0])
		copy(out[left:left+inside], in[x+left:])
		intra.Fill(out, left+inside, 0, width-left-inside, 1, in[planeWidth-1])
	}
}
