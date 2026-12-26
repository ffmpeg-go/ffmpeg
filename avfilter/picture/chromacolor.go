// filters that change the colors of YUV pictures
// Copyright (c) 2021 Paul B Mahol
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

// Ported to Go from libavfilter/vf_colorcorrect.c, libavfilter/vf_colorize.c and libavfilter/vf_monochrome.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// colorYUVFormats are the names of the formats that the filters in this file support.
const colorYUVFormats = pixels.YUVFormats8 + "yuvj411p " + pixels.YUVFormats16 + pixels.YUVAlphaFormats16

func init() {
	register := func(name, description string, options []string, create avfilterConstructor) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Options: options,
			Commands: avfilter.AllOptions,
			Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
			New: create,
		})
	}
	register("colorcorrect", "Adjust color white balance selectively for blacks and whites.",
		[]string{"rl", "bl", "rh", "bh", "saturation", "analyze"},
		func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			spot := func(name string) float32 { return float32(o.Float(name, 0, -1, 1)) }
			f := &colorCorrect{FormatFilter: pixels.NewFormatFilter(c, colorYUVFormats)}
			f.u, f.v = chromaShift{spot("bl"), spot("bh")}, chromaShift{spot("rl"), spot("rh")}
			f.saturation = float32(o.Float("saturation", 1, -3, 3))
			f.analysis = avutil.Choice(o, "analyze", analyzeNone, map[string]chromaAnalysis{
				"manual": analyzeNone, "average": analyzeAverage, "minmax": analyzeExtremes, "median": analyzeMedian,
			})
			return f, nil
		})
	register("colorize", "Overlay a solid color on the video stream.",
		[]string{"hue", "saturation", "lightness", "mix"},
		func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			f := &colorize{FormatFilter: pixels.NewFormatFilter(c, colorYUVFormats)}
			f.color = fromHSL(float32(o.Float("hue", 0, 0, 360)), float32(o.Float("saturation", 0.5, 0, 1)),
				float32(o.Float("lightness", 0.5, 0, 1)))
			f.mix = float32(o.Float("mix", 1, 0, 1))
			return f, nil
		})
	register("monochrome", "Convert video to gray using custom color filter.",
		[]string{"cb", "cr", "size", "high"},
		func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &monochrome{
				FormatFilter: pixels.NewFormatFilter(c, colorYUVFormats),
				u:            float32(o.Float("cb", 0, -1, 1)) / 2, v: float32(o.Float("cr", 0, -1, 1)) / 2,
				size: 1 / float32(o.Float("size", 1, 0.1, 10)), low: 1 - float32(o.Float("high", 0, 0, 1)),
			}, nil
		})
}

// avfilterConstructor is the type of the function New in [avfilter.Descriptor].
type avfilterConstructor = func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error)

// colorCorrect moves the chroma. The distance depends on the luma.
type colorCorrect struct {
	pixels.FormatFilter
	u, v       chromaShift
	saturation float32
	analysis   chromaAnalysis
}

// chromaShift has the distances for one plane.
type chromaShift struct{ shadows, highlights float32 }

// chromaAnalysis tells how the filter finds the distances.
type chromaAnalysis int

const (
	analyzeNone     chromaAnalysis = iota // Use the distances from the options.
	analyzeAverage                        // Move the average color to gray.
	analyzeExtremes                       // Move the smallest and the largest value of each plane to gray.
	analyzeMedian                         // Move the median of each plane to gray.
)

// FilterFrame implements [avfilter.FrameFilter].
func (c *colorCorrect) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(c.Context, frame, func(frame *avutil.Frame) {
		if frame.PixelFormat.Descriptor().Component[0].Depth > 8 {
			correctChroma[uint16](c, frame)
		} else {
			correctChroma[uint8](c, frame)
		}
	})
}

// correctChroma changes the two chroma planes.
//
// Parameters:
//   - c: the filter.
//   - frame: the picture.
func correctChroma[T uint8 | uint16](c *colorCorrect, frame *avutil.Frame) {
	d := frame.PixelFormat.Descriptor()
	limit := float32(int(1)<<d.Component[0].Depth - 1)
	scale := 1 / limit
	for i, shift := range [2]chromaShift{c.u, c.v} {
		plane := i + 1
		if c.analysis != analyzeNone {
			shift = analyzeChroma[T](c.analysis, frame, plane, limit)
		}
		size := shift.highlights - shift.shadows
		width, height := pixels.PlaneSize(frame, plane)
		for y := range height {
			lumas := pixels.PlaneRow[T](frame, 0, y<<d.ChromaShiftY, frame.Width)
			row := pixels.PlaneRow[T](frame, plane, y, width)
			for x, v := range row {
				luma := float32(lumas[x<<d.ChromaShiftX]) * scale
				chroma := float32(float32(v)*scale) - 0.5
				chroma = float32(c.saturation * (chroma + float32(luma*size) + shift.shadows))
				row[x] = T(min(max((chroma+0.5)*limit, 0), limit))
			}
		}
	}
}

// analyzeChroma calculates the distances from the values of a plane.
//
// Parameters:
//   - analysis: the method.
//   - frame: the picture.
//   - plane: the index of the plane.
//   - limit: the largest value.
func analyzeChroma[T uint8 | uint16](analysis chromaAnalysis, frame *avutil.Frame, plane int, limit float32) chromaShift {
	width, height := pixels.PlaneSize(frame, plane)
	scale := 1 / limit
	counts := make([]int, 1<<16)
	sum := 0
	for y := range height {
		for _, v := range pixels.PlaneRow[T](frame, plane, y, width) {
			counts[v]++
			sum += int(v)
		}
	}
	if analysis == analyzeAverage {
		shift := 0.5 - float32(scale*float32(sum))/float32(width*height)
		return chromaShift{shift, shift}
	}

	// quantile returns the distance for the first value that has enough values at and below it.
	quantile := func(enough int) float32 {
		count := 0
		for v, n := range counts {
			if count += n; count >= enough {
				return 0.5 - float32(scale*float32(v))
			}
		}
		return -0.5
	}
	if analysis == analyzeMedian {
		shift := quantile(width * height / 2)
		return chromaShift{shift, shift}
	}
	return chromaShift{quantile(1), quantile(width * height)}
}

// colorize gives all pixels the same color, and keeps a part of the luma.
type colorize struct {
	pixels.FormatFilter
	color  [3]float32 // The color in RGB.
	mix    float32    // The part of the luma of the input.
	tables [4]*pixels.Table
}

// fromHSL converts a color to RGB.
//
// Parameters:
//   - hue: the hue in degrees.
//   - saturation, lightness: the other values of the color, from 0 to 1.
func fromHSL(hue, saturation, lightness float32) [3]float32 {
	high := lightness + saturation - float32(lightness*saturation)
	if lightness < 0.5 {
		high = lightness * (1 + saturation)
	}
	low := float32(2*lightness) - high
	channel := func(t float32) float32 {
		if saturation == 0 {
			return lightness
		}
		if t < 0 {
			t++
		}
		if t > 1 {
			t--
		}
		switch {
		case t < 1./6:
			return low + float32(float32((high-low)*6)*t)
		case t < 1./2:
			return high
		case t < float32(2./3):
			return low + float32(float32((high-low)*(float32(2./3)-t))*6)
		}
		return low
	}
	hue /= 360
	return [3]float32{channel(hue + 1./3), channel(hue), channel(hue - 1./3)}
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (c *colorize) ConfigureInput(in *avfilter.Link) error {
	depth := in.PixelFormat.Descriptor().Component[0].Depth
	component := func(r, g, b, offset float64) int {
		v := float64(r*float64(c.color[0])) + float64(g*float64(c.color[1])) + float64(b*float64(c.color[2])) + offset
		return int(v * float64(int(1)<<depth-1))
	}
	const luma, chroma = 219. / 255, 224. / 255
	y := component(0.21260*luma, 0.71520*luma, 0.07220*luma, 0)
	u := component(-0.11457*chroma, -0.38543*chroma, 0.5*chroma, 0.5)
	v := component(0.5*chroma, -0.45415*chroma, -0.04585*chroma, 0.5)
	c.tables = [4]*pixels.Table{
		pixels.NewTable(depth, func(old int) int { return int(mix(float32(y), float32(old), c.mix)) }),
		pixels.NewTable(depth, func(int) int { return u }),
		pixels.NewTable(depth, func(int) int { return v }),
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (c *colorize) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(c.Context, frame, func(frame *avutil.Frame) { pixels.ApplyTables(frame, c.tables) })
}

// monochrome makes the picture gray. As a color filter in front of a camera, it makes the other colors darker.
type monochrome struct {
	pixels.FormatFilter
	u, v float32 // The color of the filter.
	size float32 // The range of colors. A larger number makes the range smaller.
	low  float32 // The part of the effect on the bright pixels.
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *monochrome) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(m.Context, frame, func(frame *avutil.Frame) {
		if frame.PixelFormat.Descriptor().Component[0].Depth > 8 {
			removeColors[uint16](m, frame)
		} else {
			removeColors[uint8](m, frame)
		}
	})
}

// removeColors changes a picture to gray.
//
// Parameters:
//   - m: the filter.
//   - frame: the picture.
func removeColors[T uint8 | uint16](m *monochrome, frame *avutil.Frame) {
	d := frame.PixelFormat.Descriptor()
	depth := d.Component[0].Depth
	limit := float32(int(1)<<depth - 1)
	scale := 1 / limit
	columns, rows := pixels.PlaneSize(frame, 1)
	factors := make([]float32, columns) // The effect of the color filter on each chroma value of a row.
	for y := range frame.Height {
		if row := y >> d.ChromaShiftY; y == row<<d.ChromaShiftY {
			us, vs := pixels.PlaneRow[T](frame, 1, row, columns), pixels.PlaneRow[T](frame, 2, row, columns)
			for x, u := range us {
				du := m.u - (float32(float32(u)*scale) - 0.5)
				dv := m.v - (float32(float32(vs[x])*scale) - 0.5)
				factors[x] = libm.Exp32(-clipUnit((float32(du*du) + float32(dv*dv)) * m.size))
			}
		}
		lumas := pixels.PlaneRow[T](frame, 0, y, frame.Width)
		for x, v := range lumas {
			luma := float32(v) * scale
			part := mix(envelope(luma), 1, m.low)
			luma = float32((1-part)*luma) + float32(float32(part*factors[x>>d.ChromaShiftX])*luma)
			lumas[x] = T(min(max(roundEven(luma*limit), 0), int32(limit)))
		}
	}
	for y := range rows {
		for _, plane := range []int{1, 2} {
			row := pixels.PlaneRow[T](frame, plane, y, columns)
			for x := range row {
				row[x] = 1 << (depth - 1)
			}
		}
	}
}

// envelope returns the effect of the color filter for a luma. It is smaller for very dark and very bright pixels.
//
// Parameters:
//   - luma: the luma, from 0 to 1.
func envelope(luma float32) float32 {
	const middle = float32(0.6)
	if luma < middle {
		v := 1 - luma/middle
		return 1 - float32(v*v)
	}
	v := (1 - float32(luma)) / (1 - middle)
	return float32(v*v) * (3 - float32(2*v))
}
