// a filter that blurs a picture with the mean value of a rectangle
// Copyright (c) 2002 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2011 Stefano Sabatini
// Copyright (c) 2018 Danil Iashchenko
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

// Ported to Go from libavfilter/vf_boxblur.c and libavfilter/boxblur.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "boxblur", Description: "Blur the input.", Timeline: avfilter.GenericTimeline,
		Options: []string{"luma_radius", "luma_power", "chroma_radius", "chroma_power", "alpha_radius", "alpha_power"},
		Aliases: map[string]string{
			"lr": "luma_radius", "lp": "luma_power", "cr": "chroma_radius", "cp": "chroma_power", "ar": "alpha_radius", "ap": "alpha_power",
		},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			b := &boxBlur{context: c}
			luma, power := o.String("luma_radius", "2"), o.Int("luma_power", 2, 0, math.MaxInt32)
			chroma := boxSettings{text: o.String("chroma_radius", luma), power: o.Int("chroma_power", -1, -1, math.MaxInt32)}
			alpha := boxSettings{text: o.String("alpha_radius", luma), power: o.Int("alpha_power", -1, -1, math.MaxInt32)}
			b.planes = [4]boxSettings{{text: luma, power: power}, chroma, chroma, alpha}
			for i := range b.planes {
				if b.planes[i].power < 0 {
					b.planes[i].power = power
				}
			}
			return b, nil
		},
	})
}

// boxSettings has the settings of the filter boxblur for one plane.
type boxSettings struct {
	text   string // The expression for the radius.
	radius int    // The distance from the middle to the side of the square, in pixels.
	power  int    // The number of times that the filter blurs the plane.
}

// boxBlur replaces each value with the mean value of the square around it.
type boxBlur struct {
	context *avfilter.Context
	planes  [4]boxSettings
}

// Negotiate implements [avfilter.Negotiator].
func (b *boxBlur) Negotiate() error {
	const excluded = avutil.PixelHardware | avutil.PixelBitstream | avutil.PixelPalette | avutil.PixelFloat
	b.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(func(d *avutil.PixelDescriptor) bool {
		depth := d.Component[0].Depth
		return d.Flags&excluded == 0 && (depth == 8 || depth <= 16 && d.Flags&avutil.PixelBigEndian == 0) &&
			(d.Components == 1 || d.Flags&avutil.PixelPlanar != 0 && d.Component[1].Plane != d.Component[2].Plane)
	})})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (b *boxBlur) ConfigureInput(in *avfilter.Link) error {
	d := in.PixelFormat.Descriptor()
	width, height := in.Width>>d.ChromaShiftX, in.Height>>d.ChromaShiftY
	names := []string{"w", "h", "cw", "ch", "hsub", "vsub"}
	values := []float64{
		float64(in.Width), float64(in.Height), float64(width), float64(height),
		float64(int(1) << d.ChromaShiftX), float64(int(1) << d.ChromaShiftY),
	}
	for i := range b.planes {
		p := &b.planes[i]
		radius, err := eval.Calculate(p.text, names, values)
		if err != nil {
			return err
		}
		limit := min(in.Width, in.Height)
		if i == 1 || i == 2 {
			limit = min(width, height)
		}
		p.radius = int(pixels.ToInt32(radius))
		if p.radius < 0 || 2*p.radius >= limit {
			return fmt.Errorf("the radius %d is not possible, because the limit is %d", p.radius, limit/2)
		}
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (b *boxBlur) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(b.context, frame, func(frame *avutil.Frame) {
		d := frame.PixelFormat.Descriptor()
		for i := range d.Planes() {
			p := &b.planes[i]
			switch {
			case p.radius == 0 || p.power == 0:
			case d.Component[0].Depth > 8:
				blurPlane[uint16](frame, i, p)
			default:
				blurPlane[uint8](frame, i, p)
			}
		}
	})
}

// blurPlane blurs a plane.
//
// Parameters:
//   - frame: the picture.
//   - plane: the index of the plane.
//   - p: the settings.
func blurPlane[T uint8 | uint16](frame *avutil.Frame, plane int, p *boxSettings) {
	width, height := pixels.PlaneSize(frame, plane)
	scale := boxScale(p.radius)
	out, next := make([][]T, height), make([][]T, height)
	scratch := make([]T, width*height)
	for y := range height {
		out[y], next[y] = pixels.PlaneRow[T](frame, plane, y, width), scratch[y*width:][:width]
	}
	// The passes write to the two buffers alternately. The last one must write to the picture.
	if p.power&1 != 0 {
		out, next = next, out
	}
	row, other := make([]T, width), make([]T, width)
	for y := range height {
		copy(row, pixels.PlaneRow[T](frame, plane, y, width))
		for range p.power {
			blurRow(other, row, p.radius, scale)
			row, other = other, row
		}
		copy(out[y], row)
	}
	for range p.power {
		blurColumns(next, out, p.radius, scale)
		out, next = next, out
	}
}

// boxScale returns the factor that divides a sum by the number of its values. It has 16 bits after the point.
//
// Parameters:
//   - radius: the number of values on each side.
func boxScale(radius int) uint32 {
	length := 2*radius + 1
	return uint32((1<<16 + length/2) / length)
}

// boxStart returns the sum for the first value, with the rounding offset. The values before the first one are a mirror of the
// values after it.
//
// Parameters:
//   - value: returns a value of the source.
//   - radius: the number of values on each side.
//   - scale: refer to [boxScale].
func boxStart[T uint8 | uint16](value func(i int) T, radius int, scale uint32) uint32 {
	sum := uint32(value(radius))
	for i := range radius {
		sum += 2 * uint32(value(i))
	}
	return sum*scale + 1<<15
}

// blurRow blurs a row. The sum for each value is the previous sum plus the new value minus the oldest one. Thus the time does not
// depend on the radius. If the sum is too large for 32 bits, the necessary bits are still correct.
//
// Parameters:
//   - dst: receives the values.
//   - src: the values. The number of values must be more than two times the radius.
//   - radius: the number of values on each side.
//   - scale: refer to [boxScale].
func blurRow[T uint8 | uint16](dst, src []T, radius int, scale uint32) {
	sum := boxStart(func(i int) T { return src[i] }, radius, scale)
	for x := range radius + 1 {
		sum += (uint32(src[radius+x]) - uint32(src[radius-x])) * scale
		dst[x] = T(sum >> 16)
	}
	count := len(src) - 2*radius - 1
	middle, added, removed := dst[radius+1:][:count], src[2*radius+1:][:count], src[:count]
	for x := range middle {
		sum += (uint32(added[x]) - uint32(removed[x])) * scale
		middle[x] = T(sum >> 16)
	}
	for x := len(src) - radius; x < len(src); x++ {
		sum += (uint32(src[2*len(src)-radius-x-1]) - uint32(src[x-radius-1])) * scale
		dst[x] = T(sum >> 16)
	}
}

// blurColumns blurs the columns of a plane as [blurRow] blurs a row. It operates on full rows, because the values of a column
// are far from each other in the memory.
//
// Parameters:
//   - dst: the rows that receive the values.
//   - src: the rows with the values.
//   - radius: the number of values on each side.
//   - scale: refer to [boxScale].
func blurColumns[T uint8 | uint16](dst, src [][]T, radius int, scale uint32) {
	sums := make([]uint32, len(src[0]))
	for x := range sums {
		sums[x] = boxStart(func(y int) T { return src[y][x] }, radius, scale)
	}
	for y := range src {
		added, removed := y+radius, y-radius-1
		if added >= len(src) {
			added = 2*len(src) - 1 - added
		}
		if removed < 0 {
			removed = radius - y
		}
		moveSums(dst[y], sums, src[added], src[removed], scale)
	}
}

// moveSums moves the sums of a row to the next row and writes the mean values.
//
// Parameters:
//   - dst: receives the mean values.
//   - sums: the sums.
//   - added, removed: the row that comes into the square, and the row that goes out of it.
//   - scale: refer to [boxScale].
func moveSums[T uint8 | uint16](dst []T, sums []uint32, added, removed []T, scale uint32) {
	sums, added, removed = sums[:len(dst)], added[:len(dst)], removed[:len(dst)]
	for x := range dst {
		sums[x] += (uint32(added[x]) - uint32(removed[x])) * scale
		dst[x] = T(sums[x] >> 16)
	}
}
