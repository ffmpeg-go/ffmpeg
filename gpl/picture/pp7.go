// a filter that removes the noise of a video codec with 7x7 pixels
// Copyright (c) 2005 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavfilter/vf_pp7.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "pp7", Description: "Apply Postprocessing 7 filter.", Timeline: avfilter.InternalTimeline,
		Options: []string{"qp", "mode"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &meanPostProcessor{
				postProcessor: postProcessor{
					FormatFilter: pixels.NewFormatFilter(c, "yuv444p yuv422p yuv420p yuv411p yuv410p yuv440p yuvj444p yuvj422p yuvj420p yuvj440p gbrp gray"),
					constant:     o.Int("qp", 0, 0, 64),
				},
				mode: avutil.Choice(o, "mode", meanMedium, map[string]meanMode{"hard": meanHard, "soft": meanSoft, "medium": meanMedium}),
			}, nil
		},
	})
}

// meanMode tells how the filter pp7 changes the coefficients that are larger than the threshold.
type meanMode int

const (
	meanHard   meanMode = iota // Keep them.
	meanSoft                   // Move them nearer to zero.
	meanMedium                 // Move only the ones that are not larger than two times the threshold.
)

// meanPostProcessor calculates each pixel from the transform of the 7x7 pixels around it. The transform is the same as the transforms
// of all 4x4 blocks with this pixel together.
type meanPostProcessor struct {
	postProcessor
	mode    meanMode
	columns [][4]int32 // The vertical transform of each column.
}

// meanFactors has the factor for each coefficient when the filter calculates the pixel.
var meanFactors = func() (factors [16]int32) {
	sizes := [4]int32{4, 5, 4, 10}
	for i := range factors {
		factors[i] = (1 << 16) / (sizes[i/4] * sizes[i%4])
	}
	return factors
}()

// meanThresholds returns the threshold for each coefficient.
//
// Parameters:
//   - quantizer: the quantizer of the codec.
func meanThresholds(quantizer int) (thresholds [16]int32) {
	const small, large = 2, 3.16227766017
	for i := range thresholds {
		v := float64(small * small)
		switch bits := i & 5; {
		case bits == 5:
			v = large * large
		case bits != 0:
			v = large * small
		}
		thresholds[i] = int32(math.Trunc(float64(float64(v*float64(max(quantizer, 1)))*4) - 1))
	}
	return thresholds
}

// meanTransform calculates four coefficients from seven values.
//
// Parameters:
//   - v0, v1, v2: the sums of the values with the same distance to the middle. The first one has the largest distance.
//   - middle: the value in the middle.
func meanTransform(v0, v1, v2, middle int32) (c0, c1, c2, c3 int32) {
	high, low := 2*middle-v0, 2*middle+v0
	sum, difference := v2+v1, v2-v1
	return low + sum, 2*high + difference, low - sum, high - 2*difference
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *meanPostProcessor) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return m.process(frame, func(p *postPlane) {
		const reach = 3 // The distance from the middle to the last pixel.
		m.columns = append(m.columns[:0], make([][4]int32, p.width+2*reach)...)
		last := -1
		var thresholds [16]int32
		for y := range p.height {
			var rows [2*reach + 1][]byte
			for i := range rows {
				rows[i] = p.src.Row(postBorder + y - reach + i)[postBorder-reach:][:len(m.columns)]
			}
			for x := range m.columns {
				at := func(i int) int32 { return int32(rows[i][x]) }
				c := &m.columns[x]
				c[0], c[1], c[2], c[3] = meanTransform(at(0)+at(6), at(1)+at(5), at(2)+at(4), at(3))
			}
			dst, dither := p.dst.Row(y), &blockDither[y&7]
			for x := range dst {
				if x&7 == 0 {
					if quantizer := p.quantizer(x, y); quantizer != last {
						last, thresholds = quantizer, meanThresholds(quantizer)
					}
				}
				v := (m.pixel((*[7][4]int32)(m.columns[x:]), &thresholds) + int32(dither[x&7])) >> 6
				dst[x] = uint8(min(max(v, 0), 255))
			}
		}
	})
}

// pixel returns the new value of a pixel, multiplied by 64.
//
// Parameters:
//   - c: the vertical transforms of the seven columns around the pixel.
//   - thresholds: the threshold for each coefficient.
func (m *meanPostProcessor) pixel(c *[7][4]int32, thresholds *[16]int32) int32 {
	sum := int32(0)
	for i := range 4 {
		a, b, d, e := meanTransform(c[0][i]+c[6][i], c[1][i]+c[5][i], c[2][i]+c[4][i], c[3][i])
		if i == 0 {
			sum = a * meanFactors[0] // The filter always keeps the mean value.
		} else {
			sum += m.limit(a, thresholds[i]) * meanFactors[i]
		}
		sum += m.limit(b, thresholds[4+i])*meanFactors[4+i] + m.limit(d, thresholds[8+i])*meanFactors[8+i] +
			m.limit(e, thresholds[12+i])*meanFactors[12+i]
	}
	return (sum + 1<<11) >> 12
}

// limit removes a small coefficient, and changes a large coefficient as the mode tells it.
//
// Parameters:
//   - level: the coefficient.
//   - threshold: the threshold for the coefficient.
func (m *meanPostProcessor) limit(level, threshold int32) int32 {
	size := max(level, -level)
	switch {
	case size <= threshold:
		return 0
	case m.mode == meanHard || m.mode == meanMedium && size > 2*threshold:
		return level
	}
	if level < 0 {
		threshold = -threshold
	}
	if level -= threshold; m.mode == meanMedium {
		level *= 2
	}
	return level
}
