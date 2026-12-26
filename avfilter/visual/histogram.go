// filter that shows a histogram of the samples
// Copyright (c) 2015 Paul B Mahol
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

// Ported to Go from libavfilter/avf_ahistogram.c in FFmpeg 9.1.

package visual

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	register(kind{
		name: "ahistogram", description: "Convert input audio to histogram video output.",
		options: []string{"dmode", "scale", "ascale", "acount", "rheight", "slide", "hmode"}, size: [2]int{1280, 720},
		samples: []avutil.SampleFormat{avutil.SampleFloatPlanar}, pixels: []avutil.PixelFormat{avutil.PixelFormatYUVA444P},
		make: func(o *avutil.Options) (painter, error) {
			curve := o.NamedInt("scale", 3, 0, 4, map[string]int{"lin": 0, "sqrt": 1, "cbrt": 2, "log": 3, "rlog": 4})
			return &soundHistogram{
				curve:    histogramCurves[curve],
				reverse:  curve == 4,
				separate: o.NamedInt("dmode", 0, 0, 1, map[string]int{"single": 0, "separate": 1}) == 1,
				decibels: o.NamedInt("ascale", 1, 0, 1, map[string]int{"lin": 0, "log": 1}) == 1,
				frames:   o.Int("acount", 1, -1, 100),
				ratio:    float32(o.Float("rheight", 0.1, 0, 1)),
				scroll:   o.NamedInt("slide", 0, 0, 1, map[string]int{"replace": 0, "scroll": 1}) == 1,
				signed:   o.NamedInt("hmode", 0, 0, 1, map[string]int{"abs": 0, "sign": 1}) == 1,
			}, nil
		},
	})
}

// histogramCurves has the functions that change a count. The height is the ratio to the result for the largest count.
var histogramCurves = [...]func(count float64) float64{
	func(count float64) float64 { return count }, math.Sqrt, math.Cbrt, logarithmicCount, logarithmicCount,
}

// logarithmicCount is the logarithmic curve.
//
// Parameters:
//   - count: the count.
func logarithmicCount(count float64) float64 { return libm.FastLog2(count + 1) }

// soundHistogram is the painter of ahistogram. The top of the picture shows the present histogram, and the rows below it
// show the older ones.
type soundHistogram struct {
	separate bool // Show the channels with different colors.
	curve    func(count float64) float64
	reverse  bool // The largest count has the height 0.
	decibels bool // The horizontal axis is logarithmic.
	frames   int  // The number of older frames that the histogram contains. If it is negative, it contains all frames.
	ratio    float32
	scroll   bool // Move the older rows down. If it is false, replace the oldest row.
	signed   bool

	width, height int // The size of the histogram.
	row           int // The next row below the histogram.
	groups        int // The number of histograms.
	counts        []int
	history       [][]int32 // The position in counts for each sample of the last frames. It is a ring.
	oldest        int       // The position in the ring.
}

// configure implements [painter].
func (h *soundHistogram) configure(s *screen, in *avfilter.Link) error {
	h.width, h.height = s.width, int(float32(s.height)*h.ratio)
	h.row = h.height
	h.groups = 1
	if h.separate {
		h.groups = in.Layout.Channels
	}
	// With signed samples and an even width, the largest sample has the index of the next channel.
	h.counts = make([]int, h.width*h.groups+1)
	h.history = make([][]int32, max(h.frames, 0)+1)
	return nil
}

// column returns the column for a sample.
//
// Parameters:
//   - x: the sample.
func (h *soundHistogram) column(x float32) int32 {
	size := max(x, -x)
	last := float32(h.width - 1)
	if h.decibels {
		level := min(max(1+libm.Log1032(size)/6, 0), 1)
		if !h.signed {
			return round(level * last)
		}
		center := int32(h.width / 2)
		if x > 0 {
			return center + round(level*float32(center))
		}
		return center - round(level*float32(center))
	}
	if h.signed {
		return round((1 + min(max(x, -1), 1)) * .5 * last)
	}
	return round(min(size, 1) * last)
}

// round returns the nearest integer.
//
// Parameters:
//   - v: the number.
func round(v float32) int32 { return int32(math.RoundToEven(float64(v))) }

// count adds a frame to the histogram and removes the oldest frame.
//
// Parameters:
//   - sound: the frame.
func (h *soundHistogram) count(sound *avutil.Frame) {
	columns := h.history[h.oldest]
	old := len(columns) / sound.Layout.Channels
	for i, column := range columns {
		// The last frame can be shorter than the old frame.
		if i%old < sound.Samples {
			h.counts[column]--
		}
	}
	columns = columns[:0]
	for c := range sound.Layout.Channels {
		start := int32(0)
		if h.separate {
			start = int32(c * h.width)
		}
		for _, x := range avutil.View[float32](sound.Data[c])[:sound.Samples] {
			column := start + h.column(x)
			h.counts[column]++
			columns = append(columns, column)
		}
	}
	if h.frames < 0 {
		columns = columns[:0]
	}
	h.history[h.oldest] = columns
	h.oldest = (h.oldest + 1) % len(h.history)
}

// paint implements [painter].
func (h *soundHistogram) paint(s *screen, sound *avutil.Frame) (*avutil.Frame, error) {
	first := s.canvas == nil
	h.count(sound)
	largest := 1
	for _, count := range h.counts[:h.width*h.groups] {
		largest = max(largest, count)
	}
	levels := make([]float64, h.width*h.groups)
	scale := h.curve(float64(largest))
	for i := range levels {
		levels[i] = h.curve(float64(h.counts[i])) / scale
		if h.reverse && levels[i] != 0 {
			levels[i] = 1 - levels[i]
		}
	}
	return s.draw(sound.PTS, func(canvas *avutil.Frame) {
		rows := h.height
		if first {
			rows = canvas.Height
		}
		for y := range rows {
			for p := range canvas.Data {
				line := canvas.Data[p][y*canvas.Linesize[p]:][:h.width]
				value := byte(0)
				if p == 1 || p == 2 {
					value = 127
				}
				for x := range line {
					line[x] = value
				}
			}
		}
		if h.separate {
			h.drawSeparate(canvas, levels)
		} else {
			h.drawSingle(canvas, levels)
		}
		h.move(canvas)
	})
}

// drawSingle draws one histogram for all channels.
//
// Parameters:
//   - canvas: the picture.
//   - levels: the heights from 0 to 1.
func (h *soundHistogram) drawSingle(canvas *avutil.Frame, levels []float64) {
	luma, alpha := canvas.Data[0], canvas.Data[3]
	for x, level := range levels {
		for y := h.height - int(level*float64(h.height-1)); y < h.height; y++ {
			luma[y*canvas.Linesize[0]+x] = 255
			alpha[y*canvas.Linesize[3]+x] = 255
		}
		if h.row < canvas.Height {
			h.set(canvas, x, h.row, [3]uint8{uint8(level * 255), 127, 127})
		}
	}
}

// drawSeparate draws one histogram for each channel.
//
// Parameters:
//   - canvas: the picture.
//   - levels: the heights from 0 to 1 for each channel.
func (h *soundHistogram) drawSeparate(canvas *avutil.Frame, levels []float64) {
	sums := make([][3]float32, h.width)
	for x := range sums {
		sums[x] = [3]float32{0, 127.5, 127.5}
	}
	luma := canvas.Data[0]
	for c := range h.groups {
		strength := float32(255) / float32(h.groups)
		chroma := float64(float32(float64(strength) * math.Pi))
		angle := 2 * math.Pi * float64(c) / float64(h.groups)
		color := [3]float32{strength, float32(chroma * (0.5 * libm.Sin(angle))), float32(chroma * (0.5 * libm.Cos(angle)))}
		pixel := [3]uint8{clipByte(color[0]), clipByte(128 + color[1]), clipByte(128 + color[2])}
		for x, level := range levels[c*h.width:][:h.width] {
			for y, old := h.height-int(level*float64(h.height-1)), -1; y < h.height; y++ {
				// Stop at the bar of a different channel.
				present := int(luma[y*canvas.Linesize[0]+x])
				if old >= 0 && present != old {
					break
				}
				old = present
				h.set(canvas, x, y, pixel)
			}
			for i, v := range color {
				sums[x][i] = float32(float64(sums[x][i]) + float64(level*float64(v)))
			}
		}
	}
	if h.row < canvas.Height {
		for x, sum := range sums {
			h.set(canvas, x, h.row, [3]uint8{uint8(int32(sum[0])), uint8(int32(sum[1])), uint8(int32(sum[2]))})
		}
	}
}

// set changes the color of a pixel. The pixel becomes opaque.
//
// Parameters:
//   - canvas: the picture.
//   - x, y: the position.
//   - color: the color.
func (h *soundHistogram) set(canvas *avutil.Frame, x, y int, color [3]uint8) {
	for p, v := range color {
		canvas.Data[p][y*canvas.Linesize[p]+x] = v
	}
	canvas.Data[3][y*canvas.Linesize[3]+x] = 255
}

// move selects the next row and moves the older rows.
//
// Parameters:
//   - canvas: the picture.
func (h *soundHistogram) move(canvas *avutil.Frame) {
	if h.height >= canvas.Height {
		return
	}
	if !h.scroll {
		if h.row++; h.row >= canvas.Height {
			h.row = h.height
		}
		return
	}
	for p, plane := range canvas.Data {
		stride := canvas.Linesize[p]
		copy(plane[(h.height+1)*stride:canvas.Height*stride], plane[h.height*stride:])
	}
}

// clipByte converts a number to an integer from 0 to 255.
//
// Parameters:
//   - v: the number.
func clipByte(v float32) uint8 { return uint8(min(max(v, 0), 255)) }
