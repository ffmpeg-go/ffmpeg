// a filter that changes the brightness at the sides of a picture
// Copyright (c) 2013 Clément Bœsch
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

// Ported to Go from libavfilter/vf_vignette.c in FFmpeg 9.1.

package picture

import (
	"math"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/avutil/eval"
	"github.com/ffmpeg-go/ffmpeg/internal/kernel"
	"github.com/ffmpeg-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "vignette", Description: "Make or reverse a vignette effect.", Timeline: avfilter.GenericTimeline,
		Options: []string{"angle", "x0", "y0", "mode", "eval", "dither", "aspect"}, Aliases: map[string]string{"a": "angle"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			v := &vignette{
				formatFilter: formatFilter{c, "yuv444p yuv422p yuv420p yuv411p yuv410p yuv440p rgb24 bgr24 gray"},
				backward:     o.NamedInt("mode", 0, 0, 1, map[string]int{"forward": 0, "backward": 1}) == 1,
				eachFrame:    o.NamedInt("eval", 0, 0, 1, map[string]int{"init": 0, "frame": 1}) == 1,
				dither:       o.Bool("dither", true),
				aspect:       avutil.Option(o, "aspect", avutil.Rational{Num: 1, Den: 1}, avutil.ParseRational),
			}
			for i, option := range [][2]string{{"angle", "PI/5"}, {"x0", "w/2"}, {"y0", "h/2"}} {
				var err error
				if v.expressions[i], err = eval.Parse(o.String(option[0], option[1]), vignetteNames); err != nil {
					return nil, err
				}
			}
			return v, nil
		},
	})
}

// The variables of the expressions. The order must be the same as in vignetteNames.
const (
	vignetteWidth = iota
	vignetteHeight
	vignetteFrame
	vignettePTS
	vignetteRate
	vignetteTime
	vignetteTimeBase
)

var vignetteNames = strings.Fields("w h n pts r t tb")

// vignette multiplies each pixel with a factor that depends on the distance to a center, as a lens does.
type vignette struct {
	formatFilter
	expressions    [3]*eval.Expression // The angle of the lens, and the position of the center.
	values         []float64
	backward       bool // Remove the effect of a lens.
	eachFrame      bool // Calculate the expressions again for each frame.
	dither         bool // Add noise, to hide the steps between the values.
	aspect         avutil.Rational
	scaleX, scaleY float32
	factors        [3][]float32 // The factor for each value of the planes. The planes for chroma have the same factors.
	seed           uint32       // The state of the noise.
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (v *vignette) ConfigureInput(in *avfilter.Link) error {
	v.values = make([]float64, len(vignetteNames))
	v.values[vignetteWidth], v.values[vignetteHeight] = float64(in.Width), float64(in.Height)
	v.values[vignetteTimeBase], v.values[vignetteRate] = in.TimeBase.Float(), math.NaN()
	if in.FrameRate.Num != 0 && in.FrameRate.Den != 0 {
		v.values[vignetteRate] = in.FrameRate.Float()
	}
	pixel := in.SampleAspect
	if pixel.Num == 0 || pixel.Den == 0 {
		pixel = avutil.Rational{Num: 1, Den: 1}
	}
	v.scaleX, v.scaleY = 1, 1
	if pixel.Num > pixel.Den {
		v.scaleX = float32(pixel.Mul(v.aspect.Inverse()).Float())
	} else {
		v.scaleY = float32(v.aspect.Mul(pixel.Inverse()).Float())
	}
	if !v.eachFrame {
		v.update(in, math.NaN(), math.NaN(), math.NaN())
	}
	return nil
}

// update calculates the factors.
//
// Parameters:
//   - in: the input.
//   - frame, pts, seconds: the number and the time of the frame. They are not numbers if there is no frame.
func (v *vignette) update(in *avfilter.Link, frame, pts, seconds float64) {
	v.values[vignetteFrame], v.values[vignettePTS], v.values[vignetteTime] = frame, pts, seconds
	var results [3]float64
	for i, e := range v.expressions {
		results[i] = e.Eval(v.values)
		// An expression that has no result without a frame needs the values of each frame.
		v.eachFrame = v.eachFrame || math.IsNaN(results[i])
	}
	angle, x0, y0 := float64(min(max(float32(results[0]), 0), math.Pi/2)), results[1], results[2]
	limit := libm.Hypot(float64(in.Width)/2, float64(in.Height)/2)
	all := make([]float32, in.Width*in.Height)
	for y := range in.Height {
		row, down := all[y*in.Width:][:in.Width], toInt32((float64(y)-y0)*float64(v.scaleY))
		for x := range row {
			across := toInt32((float64(x) - x0) * float64(v.scaleX))
			row[x] = v.factor(angle, libm.Hypot(float64(across), float64(down))/limit)
		}
	}
	v.distribute(in, all)
}

// distribute sets the factors for the values of each plane.
//
// Parameters:
//   - in: the input.
//   - all: the factor for each pixel.
func (v *vignette) distribute(in *avfilter.Link, all []float32) {
	d := in.PixelFormat.Descriptor()
	v.factors = [3][]float32{all}
	switch {
	case d.Planes() > 1:
		chroma := v.factors[1][:0]
		for y := 0; y < in.Height; y += 1 << d.ChromaShiftY {
			for x := 0; x < in.Width; x += 1 << d.ChromaShiftX {
				chroma = append(chroma, all[y*in.Width+x])
			}
		}
		v.factors[1], v.factors[2] = chroma, chroma
	case d.Components > 1: // The components of a pixel have the same factor.
		v.factors[0] = make([]float32, 0, len(all)*d.Components)
		for _, factor := range all {
			for range d.Components {
				v.factors[0] = append(v.factors[0], factor)
			}
		}
	}
}

// factor returns the factor for a pixel.
//
// Parameters:
//   - angle: the angle of the lens.
//   - distance: the distance to the center. It is 1 at the corner of the picture.
func (v *vignette) factor(angle, distance float64) float32 {
	factor := 0.0
	if !(distance > 1) {
		c := libm.Cos(angle * distance)
		factor = (c * c) * (c * c)
	}
	switch {
	case !v.backward:
		return float32(factor)
	case factor > 1.0/256:
		return float32(1 / factor)
	}
	return 256 // This factor is sufficient to change all values, but not zero, to the largest value.
}

// FilterFrame implements [avfilter.FrameFilter].
func (v *vignette) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if v.eachFrame {
		pts := math.NaN()
		if frame.PTS != avutil.NoTimestamp {
			pts = float64(frame.PTS)
		}
		v.update(in, float64(in.FramesOut), pts, in.PTSSeconds(frame.PTS))
	}
	noise := ditherNoise{seed: v.seed}
	if v.dither {
		noise.scale = 1.0 / (1 << 32)
	}
	return edit(v.context, frame, func(frame *avutil.Frame) {
		for i, plane := range planeRows(frame) {
			middle := min(i, 1) * 127 // The value of chroma that has no color.
			for y := range plane.height {
				scaleVignette.Best(plane.row(y), v.factors[i][y*plane.width:][:plane.width], middle, &noise)
			}
		}
		v.seed = noise.seed
	})
}

// scaleVignette multiplies the values of a row with their factors. It has a version with vectors.
var scaleVignette = kernel.New(scaleVignettePlain)

// scaleVignettePlain is the plain version of [scaleVignette].
//
// Parameters:
//   - row: the values.
//   - factors: the factor for each value.
//   - middle: the value that does not change.
//   - noise: supplies a number to add to each result.
//
// The function must not become a part of the version with vectors: its instructions for one value are slow there.
//
//go:noinline
func scaleVignettePlain(row []uint8, factors []float32, middle int, noise *ditherNoise) {
	for x, factor := range factors[:len(row)] {
		scaled := float32(factor*float32(int(row[x])-middle)) + float32(middle)
		row[x] = clipUint8(int(float64(scaled) + noise.next()))
	}
}

// clipUint8 limits a number to the range of a value with 8 bits.
//
// Parameters:
//   - v: the number.
func clipUint8(v int) uint8 { return uint8(min(max(v, 0), 255)) }

// These are the constants of the generator of the noise.
const (
	ditherFactor = 1664525
	ditherAdd    = 1013904223
)

// ditherNoise generates numbers from 0 to 1. If its scale is zero, all numbers are zero.
type ditherNoise struct {
	seed  uint32
	scale float64
}

// next returns the next number.
func (d *ditherNoise) next() float64 {
	v := float64(float64(d.seed) * d.scale)
	d.seed = d.seed*ditherFactor + ditherAdd
	return v
}
