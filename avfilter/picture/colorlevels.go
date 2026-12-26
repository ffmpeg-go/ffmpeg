// adjust the levels of the colors
// Copyright (c) 2013 Paul B Mahol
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

// Ported to Go from libavfilter/vf_colorlevels.c in FFmpeg 9.1.

package picture

import (
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	names := []string{}
	for _, end := range []string{"imin", "imax", "omin", "omax"} {
		for _, channel := range "rgba" {
			names = append(names, string(channel)+end)
		}
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "colorlevels", Description: "Adjust the color levels.", Options: append(names[:len(names):len(names)], "preserve"),
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			l := &colorLevels{FormatFilter: pixels.NewFormatFilter(c, rgbFormats+planarFloatRGB)}
			for i := range l.ranges {
				l.ranges[i] = levelRange{
					o.Float(names[i], 0, -1, 1), o.Float(names[4+i], 1, -1, 1),
					o.Float(names[8+i], 0, 0, 1), o.Float(names[12+i], 1, 0, 1),
				}
			}
			l.measure = avutil.Choice(o, "preserve", measureNone, measureNames)
			return l, nil
		},
	})
}

// colorLevels moves the darkest and the brightest value of each channel to new values.
type colorLevels struct {
	pixels.FormatFilter
	ranges  [4]levelRange // The order is RGBA.
	measure measure       // The lightness that must stay the same.
}

// levelRange has the options for one channel. If a limit of the input is negative, the filter finds it in each picture.
type levelRange struct{ inLow, inHigh, outLow, outHigh float64 }

// level calculates the new values of one channel.
type level struct{ inLow, factor, outLow float32 }

// change returns the new value.
//
// Parameters:
//   - v: the value.
func (l level) change(v float32) float32 { return float32((v-l.inLow)*l.factor) + l.outLow }

// FilterFrame implements [avfilter.FrameFilter].
func (l *colorLevels) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(l.Context, frame, func(frame *avutil.Frame) {
		switch depth := frame.PixelFormat.Descriptor().Component[0].Depth; {
		case depth == 32:
			changeLevels[float32](l, frame, 1, 1)
		case depth > 8:
			// As in FFmpeg, the options are for 16 bits, also if the values have fewer bits.
			changeLevels[uint16](l, frame, math.MaxUint16, float32(int(1)<<depth-1))
		default:
			changeLevels[uint8](l, frame, math.MaxUint8, math.MaxUint8)
		}
	})
}

// changeLevels changes all channels of a picture.
//
// Parameters:
//   - l: the filter.
//   - frame: the picture.
//   - unit: the value of the number 1 in the options.
//   - limit: the largest value.
func changeLevels[T pixels.Value](l *colorLevels, frame *avutil.Frame, unit float64, limit float32) {
	integers := unit > 1
	var levels [4]level
	for i, r := range l.ranges {
		scale := func(v float64) float32 {
			if integers {
				return float32(math.RoundToEven(v * unit))
			}
			return float32(v)
		}
		inLow, inHigh, outLow, outHigh := scale(r.inLow), scale(r.inHigh), scale(r.outLow), scale(r.outHigh)
		if inLow < 0 || inHigh < 0 {
			low, high := extremes[T](frame, i, float32(unit))
			if inLow < 0 {
				inLow = low
			}
			if inHigh < 0 {
				inHigh = high
			}
		}
		levels[i] = level{inLow, float32(float64(outHigh-outLow) / float64(inHigh-inLow)), outLow}
	}

	// number converts a result to the type of the picture. For integers, it removes the fraction.
	number := func(v float32) float32 {
		if integers {
			return float32(pixels.ToInt32(float64(v)))
		}
		return v
	}
	store := func(v float32) T {
		if integers {
			v = min(max(number(v), 0), limit)
		}
		return T(v)
	}
	if l.measure == measureNone && integers {
		var tables [4]*pixels.Table
		for i, level := range levels {
			tables[i] = pixels.NewTable(frame.PixelFormat.Descriptor().Component[0].Depth, func(v int) int {
				return int(store(level.change(float32(v))))
			})
		}
		pixels.ApplyTables(frame, tables)
		return
	}
	eachRGBRow(frame, func(row rgbRow[T]) {
		for i := 0; i < len(row.r); i += row.step {
			before := [3]float32{float32(row.r[i]), float32(row.g[i]), float32(row.b[i])}
			after := before
			for j, v := range before {
				after[j] = levels[j].change(v)
			}
			if l.measure != measureNone {
				for j, v := range after {
					after[j] = number(v)
				}
				if out := l.measure.of(after, limit); out > 0 {
					ratio := l.measure.of(before, limit) / out
					for j := range after {
						after[j] *= ratio
					}
				}
			}
			row.r[i], row.g[i], row.b[i] = store(after[0]), store(after[1]), store(after[2])
			if row.a != nil {
				row.a[i] = store(levels[3].change(float32(row.a[i])))
			}
		}
	})
}

// extremes returns the smallest and the largest value of a channel.
//
// Parameters:
//   - frame: the picture.
//   - channel: the index of the channel. The order is RGBA.
//   - limit: the result for the smallest value is not larger.
func extremes[T pixels.Value](frame *avutil.Frame, channel int, limit float32) (low, high float32) {
	low = limit
	eachRGBRow(frame, func(row rgbRow[T]) {
		smallest, largest := rowExtremes([4][]T{row.r, row.g, row.b, row.a}[channel], row.step)
		low, high = min(low, float32(smallest)), max(high, float32(largest))
	})
	return low, high
}

// These are the versions of [plainExtremes] for values that are integers.
var (
	byteExtremes = kernel.New(plainExtremes[uint8])
	wordExtremes = kernel.New(plainExtremes[uint16])
)

// rowExtremes returns the smallest and the largest value of a row.
//
// Parameters:
//   - values: the row. It must not be empty.
//   - step: the distance between two values of the channel.
func rowExtremes[T pixels.Value](values []T, step int) (low, high T) {
	if step == 1 {
		switch values := any(values).(type) {
		case []uint8:
			a, b := byteExtremes.Best(values)
			return T(a), T(b)
		case []uint16:
			a, b := wordExtremes.Best(values)
			return T(a), T(b)
		}
		return plainExtremes(values)
	}
	low, high = values[0], values[0]
	for i := step; i < len(values); i += step {
		low, high = min(low, values[i]), max(high, values[i])
	}
	return low, high
}

// plainExtremes returns the smallest and the largest value.
//
// Parameters:
//   - values: the values. There must be one or more.
func plainExtremes[T pixels.Value](values []T) (low, high T) {
	return slices.Min(values), slices.Max(values)
}
