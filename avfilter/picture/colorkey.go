// filters that find a color in RGB pictures
// Copyright (c) 2015 Timo Rothenpieler <timo@rothenpieler.org>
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

// Ported to Go from libavfilter/vf_colorkey.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// keyOptions are the options that all filters for a key color have.
var keyOptions = []string{"color", "similarity", "blend"}

func init() {
	register := func(name, description string, hold bool) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Options: keyOptions,
			Commands: avfilter.AllOptions,
			Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				return &colorKey{context: c, key: parseKey(o), hold: hold}, nil
			},
		})
	}
	register("colorkey", "Turns a certain color into transparency. Operates on RGB colors.", false)
	register("colorhold", "Turns a certain color range into gray. Operates on RGB colors.", true)
}

// key is a color, and the limits for the colors that are almost equal to it.
type key struct {
	color      [4]uint8
	similarity float32 // Colors with a smaller distance are equal.
	blend      float32 // The range of distances for a part of the effect.
}

// parseKey reads the options in keyOptions.
//
// Parameters:
//   - o: the options.
func parseKey(o *avutil.Options) key {
	return key{
		color:      avutil.Option(o, "color", [4]uint8{3: 255}, avutil.ParseColor),
		similarity: float32(o.Float("similarity", 0.01, 0.00001, 1)), blend: float32(o.Float("blend", 0, 0, 1)),
	}
}

// colorKey makes a color transparent, or it makes all other colors gray.
type colorKey struct {
	key
	context *avfilter.Context
	hold    bool // Make the other colors gray.
}

// Negotiate implements [avfilter.Negotiator].
func (k *colorKey) Negotiate() error {
	k.context.SetCommon(avfilter.Formats{
		PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName("argb rgba abgr bgra rgba64 bgra64")...),
	})
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (k *colorKey) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(k.context, frame, func(frame *avutil.Frame) {
		if in.PixelFormat.Descriptor().Component[0].Depth > 8 {
			keyRGB[uint16](k, frame)
		} else {
			keyRGB[uint8](k, frame)
		}
	})
}

// keyRGB applies the filter to a picture.
//
// Parameters:
//   - k: the filter.
//   - frame: the picture.
func keyRGB[T uint8 | uint16](k *colorKey, frame *avutil.Frame) {
	limit := int(^T(0))
	shift := frame.PixelFormat.Descriptor().Component[0].Depth
	eachRGBRow(frame, func(row rgbRow[T]) {
		for i := 0; i < len(row.r); i += row.step {
			r, g, b := int(row.r[i]), int(row.g[i]), int(row.b[i])
			opacity := k.opacity(r, g, b, limit)
			if !k.hold {
				row.a[i] = T(opacity)
				continue
			}
			if opacity == 0 {
				continue
			}
			gray := (r+g+b)/3*opacity + limit/2
			row.r[i] = T((gray + r*(limit-opacity)) >> shift)
			row.g[i] = T((gray + g*(limit-opacity)) >> shift)
			row.b[i] = T((gray + b*(limit-opacity)) >> shift)
		}
	})
}

// opacity returns zero for the key color, and the largest value for a different color.
//
// Parameters:
//   - r, g, b: the color.
//   - limit: the largest value.
func (k *colorKey) opacity(r, g, b, limit int) int {
	scale := 255 / float64(limit)
	red := float64(float64(r)*scale) - float64(k.color[0])
	green := float64(float64(g)*scale) - float64(k.color[1])
	blue := float64(float64(b)*scale) - float64(k.color[2])
	distance := math.Sqrt((float64(red*red) + float64(green*green) + float64(blue*blue)) / (255 * 255 * 3))
	if factor := 1 / k.blend; factor < 10000 {
		return int(min(max((distance-float64(k.similarity))*float64(factor), 0), 1) * float64(limit))
	}
	if distance > float64(k.similarity) {
		return limit
	}
	return 0
}
