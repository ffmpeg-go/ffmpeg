// a filter that removes visible steps between colors
// Copyright (c) 2015 Niklas Haas
// Copyright (c) 2015 Paul B Mahol
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in
// all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
// SOFTWARE.

// Ported to Go from libavfilter/vf_deband.c in FFmpeg 9.1.

package picture

import (
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// debandCoupled are the formats of the filter deband in which all planes have the same size.
const debandCoupled = "yuv444p yuvj444p yuva444p yuv444p9 yuva444p9 yuva444p10 yuv444p12 yuv444p14 yuv444p16 yuva444p16 " +
	"gbrp gbrap gbrp9 gbrp10 gbrp12 gbrp14 gbrp16 gbrap16 "

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "deband", Description: "Debands video.", Timeline: avfilter.GenericTimeline,
		Commands: avfilter.AllOptions,
		Options:  []string{"1thr", "2thr", "3thr", "4thr", "range", "direction", "blur", "coupling"},
		Aliases:  map[string]string{"r": "range", "d": "direction", "b": "blur", "c": "coupling"},
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			d := &deband{
				reach: o.Int("range", 16, math.MinInt32, math.MaxInt32), direction: float32(o.Float("direction", 2*math.Pi, -2*math.Pi, 2*math.Pi)),
				blur: o.Bool("blur", true), coupled: o.Bool("coupling", false),
			}
			d.FormatFilter = pixels.NewFormatFilter(c, debandCoupled)
			if !d.coupled {
				d.Formats += "gray gray9 gray10 gray12 gray14 gray16 yuv422p yuv420p yuv411p yuv410p yuv440p yuvj422p yuvj420p " +
					"yuvj411p yuvj440p yuva420p yuva422p yuv420p9 yuv422p9 yuva420p9 yuva422p9 yuva420p10 yuva422p10 yuv420p12 " +
					"yuv422p12 yuv420p14 yuv422p14 yuv420p16 yuv422p16 yuva420p16 yuva422p16"
			}
			for i := range d.thresholds {
				d.thresholds[i] = float32(o.Float(strconv.Itoa(i+1)+"thr", 0.02, 0.00003, 0.5))
			}
			return d, nil
		},
	})
}

// deband removes the visible steps in areas where the color changes slowly. It compares each value with four values at a
// random distance, and it uses their mean value if the difference is small.
type deband struct {
	pixels.FormatFilter
	thresholds [4]float32 // The limit for the difference in each plane, as a part of the largest value.
	reach      int        // The largest distance. If it is negative, all distances are the same.
	direction  float32    // The largest angle. If it is negative, all angles are the same.
	blur       bool       // Compare the mean value, and not each of the four values.
	coupled    bool       // Change a pixel only if the differences in all planes are small.
	offsets    [][2]int32 // The distances to the right and down for each pixel.
	farthest   int        // The largest distance in offsets.
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (d *deband) ConfigureInput(in *avfilter.Link) error {
	d.offsets = make([][2]int32, in.Width*in.Height)
	limit := float32(max(in.Width, in.Height)) // All longer distances have the same effect.
	for y := range in.Height {
		for x := range in.Width {
			random := float32(libm.Sin32(float32(float32(x)*12.9898)+float32(float32(y)*78.233)) * 43758.545)
			random -= float32(math.Floor(float64(random)))
			angle, distance := -d.direction, -d.reach
			if d.direction >= 0 {
				angle = random * d.direction
			}
			if d.reach >= 0 {
				distance = int(float32(random * float32(d.reach)))
			}
			across, down := libm.Cos32(angle)*float32(distance), libm.Sin32(angle)*float32(distance)
			offset := [2]int32{int32(min(max(across, -limit), limit)), int32(min(max(down, -limit), limit))}
			d.offsets[y*in.Width+x] = offset
			d.farthest = max(d.farthest, int(offset[0]), int(-offset[0]), int(offset[1]), int(-offset[1]))
		}
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *deband) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Replace(d.Context, frame, func(out *avutil.Frame) {
		if in.PixelFormat.Descriptor().Component[0].Depth > 8 {
			debandPicture[uint16](d, out, frame)
		} else {
			debandPicture[uint8](d, out, frame)
		}
	})
}

// debandPlane has the values that the filter needs for one plane.
type debandPlane[T uint8 | uint16] struct {
	data          []T
	stride        int
	width, height int
	threshold     int // The first difference that is too large.
}

// debandPicture applies the filter to a picture.
//
// Parameters:
//   - d: the filter.
//   - out: the output. At the start, it is a copy of the input.
//   - in: the input.
func debandPicture[T uint8 | uint16](d *deband, out, in *avutil.Frame) {
	format := in.PixelFormat.Descriptor()
	planes := make([]debandPlane[T], format.Planes())
	for i := range planes {
		p := &planes[i]
		p.width, p.height = pixels.PlaneSize(in, i)
		p.data = avutil.View[T](in.Data[i])
		p.stride = in.Linesize[i] / ((format.Component[0].Depth + 7) / 8)
		p.threshold = int(float32(float32(int(1)<<format.Component[i].Depth-1) * d.thresholds[i]))
	}
	if d.coupled {
		rows, means := make([][]T, len(planes)), make([]T, len(planes))
		for y := range in.Height {
			for i := range planes {
				rows[i] = pixels.PlaneRow[T](out, i, y, in.Width)
			}
			for x, offset := range d.offsets[y*in.Width:][:in.Width] {
				change := true
				for i := range planes {
					var small bool
					means[i], small = planes[i].mean(x, y, offset, d.blur)
					change = change && small
				}
				if change {
					for i, mean := range means {
						rows[i][x] = mean
					}
				}
			}
		}
		return
	}
	for i := range planes {
		p := &planes[i]
		for y := range p.height {
			row := pixels.PlaneRow[T](out, i, y, p.width)
			p.change(row, y, d.offsets[y*in.Width:][:p.width], d.farthest, d.blur)
		}
	}
}

// change applies the filter to one row.
//
// Parameters:
//   - row: the row of the output. At the start, it is a copy of the input.
//   - y: the index of the row.
//   - offsets: the distances for each value.
//   - farthest: the largest distance.
//   - blur: refer to mean.
func (p *debandPlane[T]) change(row []T, y int, offsets [][2]int32, farthest int, blur bool) {
	// In this part, all other values are in the picture. Thus the calculation of their positions is simple.
	first, end := farthest, p.width-farthest
	if y < farthest || y+farthest >= p.height || first >= end {
		first, end = p.width, p.width
	}
	edge := func(from, to int) {
		for x := from; x < to; x++ {
			if mean, small := p.mean(x, y, offsets[x], blur); small {
				row[x] = mean
			}
		}
	}
	edge(0, first)
	data, stride, limit := p.data, p.stride, uint(max(2*p.threshold-1, 0))
	for x := first; x < end; x++ {
		right := int(offsets[x][0])
		down, at := int(offsets[x][1])*stride, y*stride+x
		a, b, c, d := int(data[at+down+right]), int(data[at-down+right]), int(data[at-down-right]), int(data[at+down-right])
		center, mean := int(data[at]), (a+b+c+d)>>2
		// A difference is small if it is between -threshold and threshold. One comparison finds this.
		near := p.threshold - 1 - center
		difference := uint(mean + near)
		if !blur {
			difference = max(uint(a+near), uint(b+near), uint(c+near), uint(d+near))
		}
		// The result is difficult to predict. Thus the store is not in the condition, and the compiler does not make a branch.
		if difference >= limit {
			mean = center
		}
		row[x] = T(mean)
	}
	edge(end, p.width)
}

// mean returns the mean value of four values near a value. The second result tells if the difference is small.
//
// Parameters:
//   - x, y: the position of the value.
//   - offset: the distance to the other values.
//   - blur: if it is true, the function compares only the mean value. If it is false, it compares each of the values.
func (p *debandPlane[T]) mean(x, y int, offset [2]int32, blur bool) (T, bool) {
	right, left := min(max(x+int(offset[0]), 0), p.width-1), min(max(x-int(offset[0]), 0), p.width-1)
	below := min(max(y+int(offset[1]), 0), p.height-1) * p.stride
	above := min(max(y-int(offset[1]), 0), p.height-1) * p.stride
	a, b, c, d := int(p.data[below+right]), int(p.data[above+right]), int(p.data[above+left]), int(p.data[below+left])
	center, mean := int(p.data[y*p.stride+x]), (a+b+c+d)/4
	if blur {
		return T(mean), max(center-mean, mean-center) < p.threshold
	}
	return T(mean), max(a, b, c, d)-center < p.threshold && center-min(a, b, c, d) < p.threshold
}
