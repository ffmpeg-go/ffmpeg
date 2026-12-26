// a fast filter that removes the noise of a video codec
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2005 Nikolaj Poroshin <porosh3@psu.ru>
// Copyright (c) 2014 Arwa Arif <arwaarif1994@gmail.com>
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/vf_fspp.c and libavfilter/vf_fsppdsp.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "fspp", Description: "Apply Fast Simple Post-processing filter.", Timeline: avfilter.InternalTimeline,
		Options: []string{"quality", "qp", "strength", "use_bframe_qp"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			f := &fastPostProcessor{
				postProcessor: postProcessor{
					FormatFilter: pixels.NewFormatFilter(c, "yuv444p yuv422p yuv420p yuv411p yuv410p yuv440p yuvj444p yuvj422p yuvj420p yuvj440p gbrp gray"),
					constant:     o.Int("qp", 0, 0, 64), skipB: !o.Bool("use_bframe_qp", false),
				},
				quality: o.Int("quality", fastLevels-1, fastLevels-1, fastLevels),
				last:    -1,
			}
			strength := float64(16+o.Int("strength", 0, -15, 32)) / 71
			for i, v := range fastThresholds {
				f.base[i] = int16(float64(float64(v)*strength) + 0.5)
			}
			return f, nil
		},
	})
}

const (
	fastLevels = 5                     // The largest quality of the filter fspp.
	fastGroup  = 8                     // The number of columns with the same quantizer.
	fastChunk  = fastGroup * 11        // The number of columns to transform before the filter moves the data in its memory.
	fastSpace  = fastChunk + fastGroup // The number of columns in the memory.
)

// fastThresholds has the threshold for each coefficient. The coefficients in a row are in the sequence 2, 6, 0, 4, 5, 3, 1, 7.
var fastThresholds = [64]int16{
	295, 38, 71, 71, 40, 237, 296, 19,
	185, 53, 245, 102, 73, 121, 193, 27,
	141, 50, 158, 97, 73, 107, 129, 26,
	109, 45, 102, 82, 66, 98, 116, 23,
	95, 38, 71, 70, 56, 81, 94, 20,
	74, 30, 56, 56, 44, 66, 77, 15,
	50, 21, 38, 38, 30, 45, 53, 11,
	26, 11, 20, 20, 15, 23, 27, 5,
}

// column has the eight values of a column, or its coefficients.
type column [8]int16

// fastPostProcessor is almost the same as the filter spp. But it uses blocks at each second column and at each row or each second row,
// and calculates each transform of a column only one time.
type fastPostProcessor struct {
	postProcessor
	quality    int
	base       [64]int16 // The thresholds for the quantizer 1.
	thresholds [64]int16 // The thresholds for the field last.
	last       int
	sums       []int16 // The sums for 24 rows. The rows from 16 to 23 are the same as the rows from 0 to 7 after them.
	stride     int     // The number of sums in a row.
}

// Factors with 14 or 13 bits after the binary point.
const (
	fix0382 = 6270
	fix0541 = 8867
	fix0707 = 11585
	fix1306 = 21407
	fix1414 = 23170
	fix1847 = 15137
	fix2613 = -21406
	fix1082 = 8867
	root2   = 11585
)

// scaled returns the product of a value and a factor, divided by 65536.
//
// Parameters:
//   - v: the value.
//   - factor: the factor.
func scaled(v, factor int32) int32 { return v * factor >> 16 }

// FilterFrame implements [avfilter.FrameFilter].
func (f *fastPostProcessor) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if f.constant != 0 {
		f.setQuantizer(f.constant)
	}
	return f.process(frame, f.filterPlane)
}

// setQuantizer calculates the thresholds.
//
// Parameters:
//   - quantizer: the quantizer.
func (f *fastPostProcessor) setQuantizer(quantizer int) {
	if quantizer == f.last {
		return
	}
	f.last = quantizer
	for i, v := range f.base {
		f.thresholds[i] = int16(quantizer) * v
	}
}

// filterPlane filters a plane.
//
// Parameters:
//   - p: the plane.
func (f *fastPostProcessor) filterPlane(p *postPlane) {
	f.stride = p.width + 3*postBorder
	f.sums = append(f.sums[:0], make([]int16, 24*f.stride)...)
	step := fastLevels + 1 - f.quality
	// The two buffers have the coefficients of the columns and the results of the horizontal transforms.
	var source, result [fastSpace]column
	y := step
	for ; y < p.height+postBorder; y += step {
		shift := 2 - y&1 // The blocks in the even rows start one column after the blocks in the odd rows.
		row := y - postBorder/2
		pixelRow := p.src.Data[y*p.src.Stride+shift:]
		sums := f.sums[y&15*f.stride+shift:]
		forwardColumns(source[:fastGroup], pixelRow, p.src.Stride)
		x := 0
		for ; x < p.width-fastChunk+fastGroup; x += fastChunk {
			forwardColumns(source[fastGroup:], pixelRow[fastGroup+x:], p.src.Stride)
			for i := 0; i < fastChunk; i += fastGroup {
				f.setQuantizer(p.quantizer(x+i-2, row))
				f.filterRows(result[i:], source[i:], fastGroup)
			}
			inverseColumns(sums[x:], f.stride, result[:fastChunk])
			copy(source[:fastGroup], source[fastChunk:])
			copy(result[:6], result[fastChunk:])
		}
		rest := p.width + fastGroup - x
		if rest > fastGroup {
			forwardColumns(source[fastGroup:][:(rest-4)&^3], pixelRow[fastGroup+x:], p.src.Stride)
		}
		// As in FFmpeg, these columns use the last quantizer.
		f.filterRows(result[:], source[:], rest&^1)
		inverseColumns(sums[x:], f.stride, result[:rest&^3])

		if end := y - postBorder + step; end > 0 && end&7 == 0 {
			f.store(p, end-8, 8)
		}
	}
	if y&7 != 0 {
		f.store(p, (y-8)&^7, y&7)
	}
}

// forwardColumns transforms the pixels in some columns. The sequence of the coefficients is 2, 6, 0, 4, 5, 3, 1, 7.
//
// Parameters:
//   - dst: the coefficients.
//   - src: the pixels.
//   - stride: the distance between two rows of pixels.
func forwardColumns(dst []column, src []byte, stride int) {
	var rows [8][]byte
	for i := range rows {
		rows[i] = src[i*stride:][:len(dst)]
	}
	for x := range dst {
		at := func(i int) int32 { return int32(rows[i][x]) }
		s0, s1, s2, s3 := at(0)+at(7), at(1)+at(6), at(2)+at(5), at(3)+at(4)
		d0, d1, d2, d3 := at(0)-at(7), at(1)-at(6), at(2)-at(5), at(3)-at(4)
		c0, c4, c2, c6 := forwardEven(s0, s1, s2, s3)
		c1, c3, c5, c7 := forwardOdd(d0, d1, d2, d3)
		dst[x] = column{int16(c2), int16(c6), int16(c0), int16(c4), int16(c5), int16(c3), int16(c1), int16(c7)}
	}
}

// forwardEven calculates the coefficients 0, 4, 2 and 6.
//
// Parameters:
//   - s0, s1, s2, s3: the sums of the values with the same distance to the middle. The first one has the largest distance.
func forwardEven(s0, s1, s2, s3 int32) (c0, c4, c2, c6 int32) {
	outer, inner, difference := s0+s3, s1+s2, s0-s3
	z := scaled(s1-s2+difference, fix0707<<2)
	return outer + inner, outer - inner, difference + z, difference - z
}

// forwardOdd calculates the coefficients 1, 3, 5 and 7.
//
// Parameters:
//   - d0, d1, d2, d3: the differences of the values with the same distance to the middle. The first one has the largest distance.
func forwardOdd(d0, d1, d2, d3 int32) (c1, c3, c5, c7 int32) {
	a, b, c := d3+d2, d2+d1, d1+d0
	z5 := scaled(a-c, fix0382<<2)
	z2, z4, z3 := scaled(a, fix0541<<2)+z5, scaled(c, fix1306<<2)+z5, scaled(b, fix0707<<2)
	z11, z13 := d0+z3, d0-z3
	return z11 + z4, z13 - z2, z13 + z2, z11 - z4
}

// keepLarge returns the value, or zero if the value is not larger than the threshold.
//
// Parameters:
//   - v: the value.
//   - threshold: the threshold.
func keepLarge(v int32, threshold int16) int32 {
	if t := int32(threshold); uint32(v+t) >= uint32(2*t) {
		return v
	}
	return 0
}

// filterRows transforms rows with eight values, removes the small coefficients and adds the inverse transform to the results. The rows
// start in each second column.
//
// Parameters:
//   - dst: the results. The last two columns of each block have no previous result.
//   - src: the values.
//   - count: the number of columns in which a row can start.
func (f *fastPostProcessor) filterRows(dst, src []column, count int) {
	for start := 0; start < count; start += 2 {
		in, out := (*[8]column)(src[start:]), (*[8]column)(dst[start:])
		for i := range 8 {
			at := func(x int) int32 { return int32(in[x][i]) }
			t0, t1, t2, t3 := at(0)+at(7), at(1)+at(6), at(2)+at(5), at(3)+at(4)
			t7, t6, t5, t4 := at(0)-at(7), at(1)-at(6), at(2)-at(5), at(3)-at(4)
			c0, c4, c2, c6 := forwardEven(t0, t1, t2, t3)
			c1, c3, c5, c7 := forwardOdd(t7, t6, t5, t4)
			t0, t1 = keepLarge(c0, f.thresholds[i])+2, keepLarge(c2, f.thresholds[2*8+i])
			t2, t3 = keepLarge(c4, f.thresholds[4*8+i]), keepLarge(c6, f.thresholds[6*8+i])
			t4, t5 = keepLarge(c1, f.thresholds[8+i]), keepLarge(c3, f.thresholds[3*8+i])
			t6, t7 = keepLarge(c5, f.thresholds[5*8+i]), keepLarge(c7, f.thresholds[7*8+i])

			even0, even1, sum := (t0+t2)>>2, (t0-t2)>>2, (t1+t3)>>2
			difference := scaled(t1-t3, fix1414) - sum
			z13, z10, z11, z12 := t6+t5, (t6-t5)*2, t4+t7, (t4-t7)*2
			t7 = (z11 + z13) >> 2
			t5 = scaled(z11-z13, root2<<1)
			t6, t4 = inverseOdd(z10, z12, 1)
			t6 -= t7
			t5 -= t6
			t4 += t5
			a0, a3, a1, a2 := even0+sum, even0-sum, even1+difference, even1-difference
			out[0][i] += int16(a0 + t7)
			out[1][i] += int16(a1 + t6)
			out[2][i] += int16(a2 + t5)
			out[3][i] += int16(a3 - t4)
			out[4][i] += int16(a3 + t4)
			out[5][i] += int16(a2 - t5)
			out[6][i] = int16(a1 - t6)
			out[7][i] = int16(a0 - t7)
		}
	}
}

// inverseOdd calculates the products for the odd part of the inverse transform.
//
// Parameters:
//   - z10, z12: the differences of the coefficients 5 and 3, and of the coefficients 1 and 7.
//   - scale: the factor for the results.
func inverseOdd(z10, z12, scale int32) (t12, t10 int32) {
	z5 := scaled(z10+z12, fix1847)
	return (scaled(z10, fix2613) + z5) * scale, (scaled(z12, fix1082) - z5) * scale
}

// inverseColumns adds the inverse transform of columns to the sums.
//
// Parameters:
//   - sums: the sums. The first one is for the first value of the first column.
//   - stride: the distance between two rows of the sums.
//   - src: the coefficients.
func inverseColumns(sums []int16, stride int, src []column) {
	if len(src) == 0 {
		return
	}
	var rows [8][]int16
	for i := range rows {
		rows[i] = sums[i*stride:][:len(src)]
	}
	for x := range src {
		c := &src[x]
		at := func(i int) int32 { return int32(c[i]) }
		even, sum := at(2)+at(3), at(0)+at(1)
		odd, difference := at(2)-at(3), scaled(at(0)-at(1), fix1414)*4-sum
		a0, a3, a1, a2 := even+sum, even-sum, odd+difference, odd-difference
		z13, z10, z11, z12 := at(4)+at(5), at(4)-at(5), at(6)+at(7), at(6)-at(7)
		t7 := z11 + z13
		t5 := scaled(z11-z13, root2) * 8
		t6, t4 := inverseOdd(z10, z12, 8)
		t6 -= t7
		t5 -= t6
		t4 += t5
		rows[0][x] += int16((a0 + t7 + 4) >> 3)
		rows[1][x] += int16((a1 + t6 + 4) >> 3)
		rows[2][x] += int16((a2 + t5 + 4) >> 3)
		rows[3][x] += int16((a3 - t4 + 4) >> 3)
		rows[4][x] += int16((a3 + t4 + 4) >> 3)
		rows[5][x] += int16((a2 - t5 + 4) >> 3)
		rows[6][x] += int16((a1 - t6 + 4) >> 3)
		rows[7][x] += int16((a0 - t7 + 4) >> 3)
	}
}

// store converts the sums of some rows to pixels, and clears the sums that the next rows need.
//
// Parameters:
//   - p: the plane.
//   - first: the first row in the output. It is a multiple of 8.
//   - count: the number of rows. The maximum is 8.
func (f *fastPostProcessor) store(p *postPlane, first, count int) {
	scale := fastLevels - f.quality
	for i := range count {
		position := (first+postBorder)&15 + i
		row := f.sums[position*f.stride:][:f.stride]
		var more []int16 // The sums that are after the row 15.
		if position < 8 {
			more = f.sums[(position+16)*f.stride:][:f.stride]
			for x, v := range more {
				row[x] += v
			}
		}
		dither := &blockDither[i]
		for x, v := range row[postBorder:][:p.width] {
			v := (int(v) + int(dither[x&7]>>scale)) >> (6 - scale)
			if first+i < p.height {
				p.dst.Row(first + i)[x] = uint8(min(max(v, 0), 255))
			}
		}
		if position < 8 {
			clear(more)
		} else {
			clear(row)
			clear(f.sums[(position-8)*f.stride:][:f.stride])
		}
	}
}
