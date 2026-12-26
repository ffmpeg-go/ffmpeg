// filters that adjust the colors of RGB pictures
// Copyright (c) 2013-2021 Paul B Mahol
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

// Ported to Go from libavfilter/vf_colorbalance.c, libavfilter/vf_colorcontrast.c, libavfilter/vf_colortemperature.c, libavfilter/vf_vibrance.c and libavfilter/vf_exposure.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// planarFloatRGB are the names of the RGB formats with floating-point numbers.
const planarFloatRGB = "gbrpf32 gbrapf32 "

func init() {
	for _, v := range []struct {
		name, description string
		options           []string
		formats           string
		parse             func(o *avutil.Options) colorChanger
	}{
		{"colorbalance", "Adjust the color balance.",
			[]string{"rs", "gs", "bs", "rm", "gm", "bm", "rh", "gh", "bh", "pl"}, rgbFormats, newColorBalance},
		{"colorcontrast", "Adjust color contrast between RGB components.",
			[]string{"rc", "gm", "by", "rcw", "gmw", "byw", "pl"}, rgbFormats, newColorContrast},
		{"colortemperature", "Adjust color temperature of video.",
			[]string{"temperature", "mix", "pl"}, rgbFormats + planarFloatRGB, newColorTemperature},
		{"vibrance", "Boost or alter saturation.",
			[]string{"intensity", "rbal", "gbal", "bbal", "rlum", "glum", "blum", "alternate"}, rgbFormats, newVibrance},
		{"exposure", "Adjust exposure of the video stream.",
			[]string{"exposure", "black"}, planarFloatRGB, newExposure},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Options: v.options,
			Commands: avfilter.AllOptions,
			Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				return &colorFilter{pixels.NewFormatFilter(c, v.formats), v.parse(o)}, nil
			},
		})
	}
}

// colorChanger changes the colors of pixels. The new color of a pixel depends only on its color.
type colorChanger interface {
	// changeColors calculates the new colors of a row.
	//
	// Parameters:
	//   - r, g, b: the values of each channel. The function replaces them. The slices have the same length.
	//   - limit: the largest value of a channel. It is 1 if the picture has floating-point numbers.
	changeColors(r, g, b []float32, limit float32)
}

// colorFilter is a filter that uses a [colorChanger] for each pixel of an RGB picture.
type colorFilter struct {
	pixels.FormatFilter
	colors colorChanger
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *colorFilter) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(f.Context, frame, func(frame *avutil.Frame) { changePicture(frame, f.colors) })
}

// changePicture changes the color of each pixel of an RGB picture.
//
// Parameters:
//   - frame: the picture.
//   - colors: calculates the new colors.
func changePicture(frame *avutil.Frame, colors colorChanger) {
	switch depth := frame.PixelFormat.Descriptor().Component[0].Depth; {
	case depth == 32:
		eachRGBRow(frame, func(row rgbRow[float32]) { colors.changeColors(row.r, row.g, row.b, 1) })
	case depth > 8:
		changeIntegers[uint16](frame, colors, float32(int(1)<<depth-1))
	default:
		changeIntegers[uint8](frame, colors, float32(int(1)<<depth-1))
	}
}

// changeIntegers is [changePicture] for integers. It removes the fractions of the new values.
//
// Parameters:
//   - frame, colors: refer to [changePicture].
//   - limit: the largest value of a channel.
func changeIntegers[T uint8 | uint16](frame *avutil.Frame, colors colorChanger, limit float32) {
	width := frame.Width
	values := make([]float32, 3*width)
	r, g, b := values[:width], values[width:][:width], values[2*width:]
	eachRGBRow(frame, func(row rgbRow[T]) {
		channels := [3][]T{row.r, row.g, row.b}
		for i, dst := range [][]float32{r, g, b} {
			toFloats(dst, channels[i], row.step)
		}
		colors.changeColors(r, g, b, limit)
		for i, src := range [][]float32{r, g, b} {
			toIntegers(channels[i], src, limit, row.step)
		}
	})
}

// toFloats converts integers to floating-point numbers.
//
// Parameters:
//   - dst: receives the numbers.
//   - src: the integers.
//   - step: the distance between two integers.
func toFloats[T uint8 | uint16](dst []float32, src []T, step int) {
	if step == 1 {
		src = src[:len(dst)]
		if row, ok := any(src).([]uint8); ok {
			bytesToFloats.Best(dst, row)
		} else {
			wordsToFloats.Best(dst, any(src).([]uint16))
		}
		return
	}
	for x := range dst {
		dst[x] = float32(src[x*step])
	}
}

// toIntegers converts floating-point numbers to integers. It removes the fractions and moves the numbers into the range
// of the picture.
//
// Parameters:
//   - dst: receives the integers.
//   - src: the numbers.
//   - limit: the largest value.
//   - step: the distance between two integers.
func toIntegers[T uint8 | uint16](dst []T, src []float32, limit float32, step int) {
	if step == 1 {
		dst = dst[:len(src)]
		if row, ok := any(dst).([]uint8); ok {
			floatsToBytes.Best(row, src, limit)
		} else {
			floatsToWords.Best(any(dst).([]uint16), src, limit)
		}
		return
	}
	for x, v := range src {
		dst[x*step] = truncate[T](v, limit)
	}
}

// These functions convert the rows of planar pictures. They have versions with vectors.
var (
	bytesToFloats = kernel.New(convertToFloats[uint8])
	wordsToFloats = kernel.New(convertToFloats[uint16])
	floatsToBytes = kernel.New(convertToIntegers[uint8])
	floatsToWords = kernel.New(convertToIntegers[uint16])
)

// convertToFloats is [toFloats] for integers without a distance between them.
//
// Parameters:
//   - dst: receives the numbers.
//   - src: the integers. It has the length of dst.
func convertToFloats[T uint8 | uint16](dst []float32, src []T) {
	for x, v := range src[:len(dst)] {
		dst[x] = float32(v)
	}
}

// convertToIntegers is [toIntegers] for integers without a distance between them.
//
// Parameters:
//   - dst: receives the integers. It has the length of src.
//   - src: the numbers.
//   - limit: the largest value.
func convertToIntegers[T uint8 | uint16](dst []T, src []float32, limit float32) {
	dst = dst[:len(src)]
	for x, v := range src {
		dst[x] = truncate[T](v, limit)
	}
}

// truncate removes the fraction of a number and moves the number into the range of the picture.
//
// Parameters:
//   - v: the number.
//   - limit: the largest value.
func truncate[T uint8 | uint16](v, limit float32) T {
	switch {
	case v >= limit:
		return T(limit)
	case v > 0:
		return T(int32(v))
	}
	return 0
}

// clipUnit moves a number into the range from 0 to 1.
//
// Parameters:
//   - v: the number.
func clipUnit(v float32) float32 { return min(max(v, 0), 1) }

// roundEven returns the nearest integer. It selects the even one if two integers are equally near.
//
// Parameters:
//   - v: the number.
func roundEven(v float32) int32 { return int32(math.RoundToEven(float64(v))) }

// mix returns a number between two numbers.
//
// Parameters:
//   - a, b: the numbers.
//   - part: the part of b, from 0 to 1.
func mix(a, b, part float32) float32 { return float32(a) + float32((float32(b)-float32(a))*part) }

// extremeSum returns the sum of the largest and the smallest channel. It is two times the lightness.
//
// Parameters:
//   - r, g, b: the color.
func extremeSum(r, g, b float32) float32 { return max(r, g, b) + min(r, g, b) }

// colorBalance adds a value to each channel. The value depends on the lightness of the pixel.
type colorBalance struct {
	r, g, b  toneRange
	preserve bool // Keep the lightness.
}

// toneRange has the changes of one channel for dark, medium and light colors.
type toneRange struct{ shadows, midtones, highlights float32 }

// newColorBalance makes the part of the filter colorbalance that changes the colors.
//
// Parameters:
//   - o: the options.
func newColorBalance(o *avutil.Options) colorChanger {
	tones := func(channel string) toneRange {
		value := func(tone string) float32 { return float32(o.Float(channel+tone, 0, -1, 1)) }
		return toneRange{value("s"), value("m"), value("h")}
	}
	return &colorBalance{tones("r"), tones("g"), tones("b"), o.Bool("pl", false)}
}

// toneWeights returns how much each tone has an effect on a color.
//
// Parameters:
//   - lightness: the sum of the largest and the smallest channel.
func toneWeights(lightness float32) toneRange {
	const slope, edge, scale = 4, float32(0.333), float32(0.7)
	ramp := func(distance float32) float32 { return clipUnit(float32(distance*slope) + 0.5) }
	return toneRange{
		ramp(edge-lightness) * scale,
		float32(ramp(lightness-edge)*ramp(1-lightness-edge)) * scale,
		ramp(lightness+edge-1) * scale,
	}
}

// change returns the new value of a channel.
//
// Parameters:
//   - v: the value.
//   - w: the weights from [toneWeights].
func (t toneRange) change(v float32, w toneRange) float32 {
	v += float32(t.shadows * w.shadows)
	v += float32(t.midtones * w.midtones)
	v += float32(t.highlights * w.highlights)
	return clipUnit(v)
}

// changeColors implements [colorChanger].
func (c *colorBalance) changeColors(rs, gs, bs []float32, limit float32) {
	for i := range rs {
		r, g, b := rs[i]/limit, gs[i]/limit, bs[i]/limit
		lightness := extremeSum(r, g, b)
		w := toneWeights(lightness)
		r, g, b = c.r.change(r, w), c.g.change(g, w), c.b.change(b, w)
		if c.preserve {
			r, g, b = withLightness(r, g, b, lightness/2)
		}
		rs[i], gs[i], bs[i] = float32(roundEven(r*limit)), float32(roundEven(g*limit)), float32(roundEven(b*limit))
	}
}

// withLightness returns a color with the same hue and with a different lightness.
//
// Parameters:
//   - r, g, b: the color.
//   - lightness: the new lightness, from 0 to 1.
func withLightness(r, g, b, lightness float32) (_, _, _ float32) {
	high, low := max(r, g, b), min(r, g, b)
	hue := float32(0)
	switch size := high - low; {
	case size == 0:
	case high == r:
		hue = 60 * ((g - b) / size)
	case high == g:
		hue = 60 * (2 + (b-r)/size)
	default:
		hue = 60 * (4 + (r-g)/size)
	}
	if hue < 0 {
		hue += 360
	}
	saturation := float32(0)
	if high != 1 && low != 0 {
		saturation = (high - low) / (1 - max(2*lightness-1, 1-2*lightness))
	}
	amplitude := saturation * min(lightness, 1-lightness)
	channel := func(offset float32) float32 {
		k := offset + hue/30
		if k >= 12 {
			k -= 12
		}
		return clipUnit(lightness - float32(amplitude*max(min(k-3, 9-k, 1), -1)))
	}
	return channel(0), channel(8), channel(4)
}

// colorContrast makes the difference between a channel and the two other channels larger or smaller.
type colorContrast struct {
	red, green, blue                   float32 // The change of each contrast.
	redWeight, greenWeight, blueWeight float32
	preserve                           float32 // The part of the correction for the lightness.
}

// newColorContrast makes the part of the filter colorcontrast that changes the colors.
//
// Parameters:
//   - o: the options.
func newColorContrast(o *avutil.Options) colorChanger {
	value := func(name string, low float64) float32 { return float32(o.Float(name, 0, low, 1)) }
	return &colorContrast{
		value("rc", -1) / 2, value("gm", -1) / 2, value("by", -1) / 2,
		value("rcw", 0), value("gmw", 0), value("byw", 0), value("pl", 0),
	}
}

// epsilon is the distance between 1 and the next number of the type float32.
const epsilon = 0x1p-23

// changeColors implements [colorChanger].
func (c *colorContrast) changeColors(rs, gs, bs []float32, limit float32) {
	sum := c.greenWeight + c.blueWeight + c.redWeight
	if sum <= epsilon {
		return
	}
	scale := 1 / sum
	for i := range rs {
		r, g, b := rs[i], gs[i], bs[i]
		red := (r - float32((g+b)*0.5)) * c.red
		green := (g - float32((b+r)*0.5)) * c.green
		blue := (b - float32((r+g)*0.5)) * c.blue

		// The parameters are the new values of the channel with only one of the contrasts.
		combine := func(green, blue, red float32) float32 {
			weighted := float32(green*c.greenWeight) + float32(blue*c.blueWeight) + float32(red*c.redWeight)
			return min(max(weighted*scale, 0), limit)
		}
		newR := combine(r-float32(green), r-float32(blue), r+float32(red))
		newG := combine(g+float32(green), g-float32(blue), g-float32(red))
		newB := combine(b-float32(green), b+float32(blue), b-float32(red))

		factor := extremeSum(r, g, b) / (extremeSum(newR, newG, newB) + epsilon)
		rs[i] = mix(newR, newR*factor, c.preserve)
		gs[i] = mix(newG, newG*factor, c.preserve)
		bs[i] = mix(newB, newB*factor, c.preserve)
	}
}

// colorTemperature multiplies the channels by the color of a black body.
type colorTemperature struct {
	r, g, b  float32
	mix      float32 // The part of the new color in the output.
	preserve float32 // The part of the correction for the lightness.
}

// newColorTemperature makes the part of the filter colortemperature that changes the colors.
//
// Parameters:
//   - o: the options.
func newColorTemperature(o *avutil.Options) colorChanger {
	c := &colorTemperature{r: 1, b: 1}
	kelvin := float32(o.Float("temperature", 6500, 1000, 40000)) / 100
	if kelvin <= 66 {
		c.g = clipUnit(float32(0.39008157876901960784*libm.Log32(kelvin)) - 0.63184144378862745098)
	} else {
		t := max(kelvin-60, 0)
		c.r = clipUnit(1.29293618606274509804 * libm.Pow32(t, -0.1332047592))
		c.g = clipUnit(1.12989086089529411765 * libm.Pow32(t, -0.0755148492))
	}
	if kelvin <= 19 {
		c.b = 0
	} else if kelvin < 66 {
		c.b = clipUnit(float32(0.54320678911019607843*libm.Log32(kelvin-10)) - 1.19625408914)
	}
	c.mix, c.preserve = float32(o.Float("mix", 1, 0, 1)), float32(o.Float("pl", 0, 0, 1))
	return c
}

// changeColors implements [colorChanger].
func (c *colorTemperature) changeColors(rs, gs, bs []float32, _ float32) {
	for i := range rs {
		r, g, b := rs[i], gs[i], bs[i]
		newR, newG, newB := mix(r, r*c.r, c.mix), mix(g, g*c.g, c.mix), mix(b, b*c.b, c.mix)
		factor := (extremeSum(r, g, b) + epsilon) / (extremeSum(newR, newG, newB) + epsilon)
		rs[i] = mix(newR, newR*factor, c.preserve)
		gs[i] = mix(newG, newG*factor, c.preserve)
		bs[i] = mix(newB, newB*factor, c.preserve)
	}
}

// vibrance changes the saturation. The change is smaller for colors that already have a large saturation.
type vibrance struct {
	r, g, b vibranceChannel
}

// vibranceChannel has the options for one channel.
type vibranceChannel struct {
	luma      float32 // The part of the channel in the luma.
	intensity float32
	slope     float32 // The change of the effect for a larger saturation.
}

// newVibrance makes the part of the filter vibrance that changes the colors.
//
// Parameters:
//   - o: the options.
func newVibrance(o *avutil.Options) colorChanger {
	intensity := float32(o.Float("intensity", 0, -2, 2))
	direction := float32(-1)
	if o.Bool("alternate", false) {
		direction = 1
	}
	channel := func(name string, luma float64) vibranceChannel {
		c := vibranceChannel{luma: float32(o.Float(name+"lum", luma, 0, 1))}
		c.intensity = intensity * float32(o.Float(name+"bal", 1, -10, 10))
		c.slope = -direction
		if c.intensity > 0 {
			c.slope = direction
		}
		return c
	}
	return &vibrance{channel("r", 0.212656), channel("g", 0.715158), channel("b", 0.072186)}
}

// change returns the new value of a channel.
//
// Parameters:
//   - v: the value.
//   - luma: the luma of the pixel.
//   - saturation: the difference between the largest and the smallest channel.
func (c *vibranceChannel) change(v, luma, saturation float32) float32 {
	return mix(luma, v, 1+float32(c.intensity*(1-float32(c.slope*saturation))))
}

// changeColors implements [colorChanger].
func (c *vibrance) changeColors(rs, gs, bs []float32, limit float32) {
	scale := 1 / limit
	for i := range rs {
		r, g, b := rs[i]*scale, gs[i]*scale, bs[i]*scale
		saturation := max(r, g, b) - min(r, g, b)
		luma := float32(g*c.g.luma) + float32(r*c.r.luma) + float32(b*c.b.luma)
		rs[i] = c.r.change(r, luma, saturation) * limit
		gs[i] = c.g.change(g, luma, saturation) * limit
		bs[i] = c.b.change(b, luma, saturation) * limit
	}
}

// exposure moves the black level and multiplies all channels.
type exposure struct{ black, scale float32 }

// newExposure makes the part of the filter exposure that changes the colors.
//
// Parameters:
//   - o: the options.
func newExposure(o *avutil.Options) colorChanger {
	black := float32(o.Float("black", 0, -1, 1))
	white := float32(math.Exp2(-float64(float32(o.Float("exposure", 0, -3, 3)))))
	size := max(white-black, black-white)
	if size <= 0 {
		size = 1. / 1024
	}
	return &exposure{black, 1 / size}
}

// changeColors implements [colorChanger].
func (e *exposure) changeColors(r, g, b []float32, _ float32) {
	for _, channel := range [][]float32{r, g, b} {
		for i, v := range channel {
			channel[i] = (v - e.black) * e.scale
		}
	}
}
