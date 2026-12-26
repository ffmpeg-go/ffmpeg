// filter that removes fast changes of the brightness
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavfilter/vf_deflicker.c in FFmpeg 9.1.

package picture

import (
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "deflicker", Description: "Remove temporal frame luminance variations.",
		Options: []string{"size", "mode", "bypass"}, Aliases: map[string]string{"s": "size", "m": "mode"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			d := &deflicker{
				FormatFilter: pixels.NewFormatFilter(c, pixels.YUVFormats8+"yuvj411p "+pixels.YUVFormats16+pixels.YUVAlphaFormats16+pixels.GrayFormats),
				lightness:    make([]float32, o.Int("size", 5, 2, 129)), bypass: o.Bool("bypass", false),
			}
			mode := o.NamedInt("mode", 0, 0, len(brightnessMeans)-1,
				map[string]int{"am": 0, "gm": 1, "hm": 2, "qm": 3, "cm": 4, "pm": 5, "median": 6})
			d.mean = brightnessMeans[min(mode, len(brightnessMeans)-1)]
			return d, nil
		},
	})
}

// brightnessMeans are the functions for the option "mode".
var brightnessMeans = [...]func(values []float32) float32{
	arithmeticMean, geometricMean, harmonicMean, quadraticMean, cubicMean, powerMean, middleFrame,
}

// meanOver returns the sum of the results of a function divided by the number of values.
//
// Parameters:
//   - values: the values.
//   - f: the function.
func meanOver(values []float32, f func(v float32) float32) float32 {
	sum := float32(0)
	for _, v := range values {
		sum += f(v)
	}
	return sum / float32(len(values))
}

// arithmeticMean and the next functions calculate the mean brightness.
//
// Parameters:
//   - values: the brightness of each frame.
func arithmeticMean(values []float32) float32 {
	return meanOver(values, func(v float32) float32 { return v })
}

func geometricMean(values []float32) float32 {
	product := float32(1)
	for _, v := range values {
		product *= v
	}
	return float32(libm.Pow(float64(product), float64(1/float32(len(values)))))
}

func harmonicMean(values []float32) float32 {
	sum := float32(0)
	for _, v := range values {
		sum += 1 / v
	}
	return float32(len(values)) / sum
}

func quadraticMean(values []float32) float32 {
	return float32(math.Sqrt(float64(meanOver(values, func(v float32) float32 { return float32(v * v) }))))
}

func cubicMean(values []float32) float32 {
	return libm.Cbrt32(meanOver(values, func(v float32) float32 { return float32(float32(v*v) * v) }))
}

func powerMean(values []float32) float32 {
	size := float32(len(values))
	return libm.Pow32(meanOver(values, func(v float32) float32 { return libm.Pow32(v, size) }), 1/size)
}

// middleFrame returns the brightness of one frame. FFmpeg has the name "median" for it. But FFmpeg compares the addresses of the values
// and not the values. Thus its sorting function always makes the same exchanges, and this function finds the same frame.
//
// Parameters: refer to [arithmeticMean].
func middleFrame(values []float32) float32 {
	// Each step of the function exchanges two values and then continues with two values fewer. This loop goes back through the steps.
	index := len(values) / 2
	for n := 4 + len(values)%2; n <= len(values); n += 2 {
		switch middle := (n - 1) / 2; index {
		case middle:
			index = n - 2
		case n - 2:
			index = middle
		}
	}
	return values[index]
}

// deflicker gives each frame the mean brightness of the frame and of the frames after it.
type deflicker struct {
	pixels.FormatFilter
	mean      func(values []float32) float32
	bypass    bool // Do not change the pixels, but only the metadata.
	frames    []*avutil.Frame
	lightness []float32 // The mean value of the first plane of each frame. Its size is the number of frames for the calculation.
}

// Close implements [avfilter.Closer].
func (d *deflicker) Close() {
	for _, frame := range d.frames {
		frame.Release()
	}
	d.frames = nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *deflicker) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	lightness := meanLightness(frame)
	d.frames = append(d.frames, frame)
	if len(d.frames) <= len(d.lightness) {
		d.lightness[len(d.frames)-1] = lightness
		return nil
	}
	return d.send(lightness)
}

// RequestFrame implements [avfilter.Requester]. At the end, the brightness of the last frame replaces the brightness of the next frames.
func (d *deflicker) RequestFrame(*avfilter.Link) error {
	err := d.Context.Inputs[0].RequestFrame()
	if err != io.EOF || len(d.frames) == 0 {
		return err
	}
	return d.send(d.lightness[len(d.frames)-1])
}

// send changes the brightness of the first frame and sends it.
//
// Parameters:
//   - next: the brightness of the frame that replaces it in the calculation.
func (d *deflicker) send(next float32) error {
	frame, lightness := d.frames[0], d.lightness[0]
	factor := d.mean(d.lightness) / lightness
	copy(d.lightness, d.lightness[1:])
	d.lightness[min(len(d.frames), len(d.lightness))-1] = next
	d.frames = d.frames[1:]

	note(frame, "deflicker.luminance", float64(lightness))
	note(frame, "deflicker.new_luminance", float64(lightness*factor))
	note(frame, "deflicker.relative_change", float64(factor-1))
	if d.bypass {
		return d.Context.Outputs[0].Push(frame)
	}
	depth := frame.PixelFormat.Descriptor().Component[0].Depth
	limit := float32(int(1)<<depth - 1)
	factor = min(max(factor, 0), limit)
	table := pixels.NewTable(depth, func(v int) int { return int(min(float32(v)*factor, limit)) })
	return pixels.Edit(d.Context, frame, func(frame *avutil.Frame) { pixels.ApplyTables(frame, [4]*pixels.Table{table}) })
}

// meanLightness returns the mean value of the first plane of a picture.
//
// Parameters:
//   - frame: the picture.
func meanLightness(frame *avutil.Frame) float32 {
	sum := 0
	for y := range frame.Height {
		if frame.PixelFormat.Descriptor().Component[0].Depth > 8 {
			sum += sumRow(pixels.PlaneRow[uint16](frame, 0, y, frame.Width))
		} else {
			sum += sumRow(pixels.PlaneRow[uint8](frame, 0, y, frame.Width))
		}
	}
	return float32(sum) / float32(frame.Width*frame.Height)
}

// sumRow adds the values of a row.
//
// Parameters:
//   - row: the row.
func sumRow[T uint8 | uint16](row []T) (sum int) {
	for _, v := range row {
		sum += int(v)
	}
	return sum
}
