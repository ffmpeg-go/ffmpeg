// filters that compare the hue, the saturation and the value of a color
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

// Ported to Go from libavfilter/vf_hsvkey.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	register := func(name, description, formats string, hold bool) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Options: []string{"hue", "sat", "val", "similarity", "blend"},
			Commands: avfilter.AllOptions,
			Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				k := &hsvKey{
					FormatFilter: pixels.NewFormatFilter(c, formats), hold: hold,
					saturation: float32(o.Float("sat", 0, -1, 1)), value: float32(o.Float("val", 0, -1, 1)),
					similarity: float32(o.Float("similarity", 0.01, 0.00001, 1)), blend: float32(o.Float("blend", 0, 0, 1)),
				}
				// The hue of FFmpeg starts at a different angle and has the opposite direction.
				hue := float32(o.Float("hue", 0, -360, 360))
				angle := math.Pi * math.Mod(float64(526-float32(math.Abs(float64(hue)))), 360) / 180
				k.hue, k.anyHue = float32(angle), hue <= 0 && angle != 0
				return k, nil
			},
		})
	}
	register("hsvkey", "Turns a certain HSV range into transparency. Operates on YUV colors.", keyFormats, false)
	register("hsvhold", "Turns a certain HSV range into gray.", holdFormats, true)
}

// hsvKey makes a range of colors transparent, or it makes all other colors gray.
type hsvKey struct {
	pixels.FormatFilter
	hold              bool // Make the other colors gray.
	hue               float32
	anyHue            bool    // The hue of a color has no effect.
	saturation, value float32 // If one of them is negative, the property has no effect.
	similarity, blend float32
}

// FilterFrame implements [avfilter.FrameFilter].
func (k *hsvKey) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(k.Context, frame, func(frame *avutil.Frame) {
		limit := 1<<frame.PixelFormat.Descriptor().Component[0].Depth - 1
		c := hsvComparison{hsvKey: k, limit: float32(limit), scale: 1 / float32(limit), middle: float32(limit) / 2, last: [2]int{-1, -1}}
		switch {
		case k.hold && limit > 255:
			holdHSV[uint16](&c, frame, c.middle)
		case k.hold:
			holdHSV[uint8](&c, frame, 128)
		case limit > 255:
			keyHSV[uint16](&c, frame)
		default:
			keyHSV[uint8](&c, frame)
		}
	})
}

// hsvComparison compares colors with the key.
type hsvComparison struct {
	*hsvKey
	limit, scale, middle float32
	last                 [2]int // The chroma of the last call. Often the next color has the same chroma.
	result               hsvChroma
}

// hsvChroma has the results that depend only on the chroma of a color.
type hsvChroma struct {
	saturation float32
	cosine     float32 // The cosine of the difference between the hue and the hue of the key.
}

// chroma calculates the results for the chroma of a color.
//
// Parameters:
//   - u, v: the chroma.
func (c *hsvComparison) chroma(u, v int) hsvChroma {
	if c.last == [2]int{u, v} {
		return c.result
	}
	uf, vf := float32(u)-c.middle, float32(v)-c.middle
	r := hsvChroma{-c.saturation, 1}
	if c.saturation >= 0 {
		square := float32(uf*uf) + float32(vf*vf)
		r.saturation = float32(math.Sqrt(float64(square / (float32(c.middle*c.middle) * 2))))
	}
	if !c.anyHue {
		hue := float32(float64(libm.Atan232(uf, vf)) + math.Pi)
		r.cosine = libm.Cos32(c.hue - hue)
	}
	c.last, c.result = [2]int{u, v}, r
	return r
}

// part returns the part of the effect for a color. It is zero for the key, and the largest value for a different color.
//
// Parameters:
//   - chroma: the results for the chroma of the color.
//   - y: the luma of the color.
func (c *hsvComparison) part(chroma hsvChroma, y int) int {
	value := c.scale * float32(y)
	if c.value < 0 {
		value = -c.value
	}
	keySaturation, keyValue := max(c.saturation, -c.saturation), max(c.value, -c.value)
	saturation, difference := chroma.saturation, value-keyValue
	squares := float32(float32(saturation*saturation)*float32(value*value)) +
		float32(float32(keySaturation*keySaturation)*float32(keyValue*keyValue))
	product := float32(float32(float32(2*saturation)*value)*keySaturation) * keyValue
	sum := squares - float32(product*chroma.cosine) + float32(difference*difference)
	distance := float32(math.Sqrt(float64(max(sum, 0))))
	switch {
	case distance < c.similarity:
		return 0
	case c.blend > 0x1p-126:
		return int(min(max((distance-c.similarity)/c.blend, 0), 1) * c.limit)
	}
	return int(c.limit)
}

// keyHSV calculates the alpha.
//
// Parameters:
//   - c: the key.
//   - frame: the picture.
func keyHSV[T uint8 | uint16](c *hsvComparison, frame *avutil.Frame) {
	d := frame.PixelFormat.Descriptor()
	columns, rows := pixels.PlaneSize(frame, 1)
	chroma := make([]hsvChroma, columns)
	for row := range rows {
		us, vs := pixels.PlaneRow[T](frame, 1, row, columns), pixels.PlaneRow[T](frame, 2, row, columns)
		for x := range chroma {
			chroma[x] = c.chroma(int(us[x]), int(vs[x]))
		}
		for y := row << d.ChromaShiftY; y < min((row+1)<<d.ChromaShiftY, frame.Height); y++ {
			alphas := pixels.PlaneRow[T](frame, 3, y, frame.Width)
			for x, luma := range pixels.PlaneRow[T](frame, 0, y, frame.Width) {
				alphas[x] = T(c.part(chroma[x>>d.ChromaShiftX], int(luma)))
			}
		}
	}
}

// holdHSV makes the colors that are different from the key gray.
//
// Parameters:
//   - c: the key.
//   - frame: the picture.
//   - gray: the chroma of gray.
func holdHSV[T uint8 | uint16](c *hsvComparison, frame *avutil.Frame, gray float32) {
	d := frame.PixelFormat.Descriptor()
	columns := frame.Width >> d.ChromaShiftX
	for y := range frame.Height >> d.ChromaShiftY {
		luma := pixels.PlaneRow[T](frame, 0, y<<d.ChromaShiftY, frame.Width)
		us, vs := pixels.PlaneRow[T](frame, 1, y, columns), pixels.PlaneRow[T](frame, 2, y, columns)
		for x, u := range us {
			part := c.part(c.chroma(int(u), int(vs[x])), int(luma[x<<d.ChromaShiftX]))
			if part == 0 {
				continue
			}
			factor := 1 - float32(float32(part)*c.scale)
			us[x] = T(gray + float32((float32(u)-gray)*factor))
			vs[x] = T(gray + float32((float32(vs[x])-gray)*factor))
		}
	}
}
