// The filter latticepal. It converts a picture to a palette of colors on a lattice.
// Copyright (c) 2026 Michael Niedermayer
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

// Ported to Go from libavfilter/vf_latticepal.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/swscale"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "latticepal", Description: "Convert RGB to PAL8 using a per-frame FCC lattice palette.",
		Options: []string{"density", "max_colors", "alpha", "refine", "dither"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			l := &latticePalette{context: c, components: 3, density: o.Int("density", 20, 1, 255), limit: o.Int("max_colors", 256, 2, 256)}
			if o.Bool("alpha", false) {
				l.components = 4
			}
			l.refine = avutil.Choice(o, "refine", refineNone, map[string]latticeRefine{
				"none": refineNone, "full": refineFull, "residual": refineResidual, "batched": refineBatched,
			})
			l.dither = avutil.Choice(o, "dither", latticeDiffusion, map[string]latticeDither{
				"none": latticeNoDither, "bayer": latticeBayer, "blue_noise": latticeBlueNoise, "floyd_steinberg": latticeDiffusion,
			})
			if l.components == 4 && l.density > 64 { // The table would be too large.
				return nil, errors.New("with alpha, the density must not be more than 64")
			}
			return l, nil
		},
	})
}

// latticeRefine selects the correction of the pixels after the removal of colors.
type latticeRefine int

const (
	refineNone     latticeRefine = iota // The nearest color replaces a removed color.
	refineFull                          // Convert the picture again with the final colors.
	refineResidual                      // Distribute only the errors from the removed colors.
	refineBatched                       // Remove a part of the colors, convert the picture again, and repeat this.
)

// latticeDither selects the method that hides the steps between the colors.
type latticeDither int

const (
	latticeNoDither latticeDither = iota
	latticeBayer
	latticeBlueNoise
	latticeDiffusion
)

// latticePalette makes a palette for each picture. The colors are points of a lattice. If a picture has too many of these
// colors, the filter removes the colors that have the smallest effect.
type latticePalette struct {
	context    *avfilter.Context
	density    int
	limit      int // The maximum number of colors.
	components int
	refine     latticeRefine
	dither     latticeDither

	points   colorPoints
	offsets  [4]int // The position of each component in a pixel. The value of alpha is -1 for a format without alpha.
	step     int    // The number of bytes for each pixel.
	patterns ditherPatterns
	errors   errorRows
	source   [][4]int32 // The colors of one row.
	assigned []int32    // The index of the color of each pixel.
	previous [paletteSize]uint32
}

// Negotiate implements [avfilter.Negotiator].
func (l *latticePalette) Negotiate() error {
	l.context.Inputs[0].To.PixelFormats = avfilter.NewList(
		avfilter.PixelFormatsByName("rgb24 bgr24 rgba bgra argb abgr rgb0 bgr0 0rgb 0bgr")...)
	l.context.Outputs[0].From.PixelFormats = avfilter.NewList(avutil.PixelFormatPAL8)
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (l *latticePalette) ConfigureInput(in *avfilter.Link) error {
	descriptor := in.PixelFormat.Descriptor()
	l.step = descriptor.Component[0].Step
	l.offsets[3] = -1
	for i := range descriptor.Components {
		l.offsets[i] = descriptor.Component[i].Offset
	}
	l.points = newColorPoints(l.density, l.components)
	switch l.dither {
	case latticeBayer:
		l.patterns = orderedPatterns(l.density)
	case latticeBlueNoise:
		l.patterns = noisePatterns(l.density, l.components)
	}
	l.errors = newErrorRows(in.Width)
	l.source = make([][4]int32, in.Width)
	l.assigned = make([]int32, in.Width*in.Height)
	for i := range l.previous {
		l.previous[i] = 0xff000000
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (l *latticePalette) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	defer frame.Release()
	out, err := l.context.Outputs[0].NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(frame)
	l.points.clear()
	l.convert(frame)
	if len(l.points.colors) > l.limit {
		l.reduce(frame)
	}
	l.selectSlots()
	copy(avutil.View[uint32](out.Data[1]), l.previous[:])
	for y := range out.Height {
		assigned := l.assigned[y*out.Width:]
		for x, row := 0, pixels.PlaneRow[uint8](out, 0, y, out.Width); x < len(row); x++ {
			row[x] = l.points.colors[assigned[x]].slot
		}
	}
	return l.context.Outputs[0].Push(out)
}

// readRow reads the colors of one row. A component that is not necessary, or that the format does not have, is 255.
//
// Parameters:
//   - frame: the picture.
//   - y: the index of the row.
func (l *latticePalette) readRow(frame *avutil.Frame, y int) {
	row := pixels.PlaneRow[uint8](frame, 0, y, frame.Width*l.step)
	red, green, blue, alpha := l.offsets[0], l.offsets[1], l.offsets[2], l.offsets[3]
	for x := range l.source {
		pixel := row[x*l.step:][:l.step]
		color := [4]int32{int32(pixel[red]), int32(pixel[green]), int32(pixel[blue]), 255}
		if alpha >= 0 && l.components == 4 {
			color[3] = int32(pixel[alpha])
		}
		l.source[x] = color
	}
}

// convert finds the nearest point of the lattice for each pixel, and it counts the pixels of each color.
//
// Parameters:
//   - frame: the picture.
func (l *latticePalette) convert(frame *avutil.Frame) {
	if l.dither == latticeDiffusion {
		l.diffuse(frame, l.points.add)
		return
	}
	for y := range frame.Height {
		l.readRow(frame, y)
		assigned := l.assigned[y*frame.Width:][:frame.Width]
		for x := range l.source {
			color := l.source[x]
			if l.patterns.values != nil {
				for i, change := range l.patterns.at(x, y) {
					color[i] += change
				}
			}
			assigned[x] = int32(l.points.add(l.points.quantize(&color)))
		}
	}
}

// diffuse selects a color for each pixel. It distributes the errors to the next pixels.
//
// Parameters:
//   - frame: the picture. If it is nil, the function uses the colors that the pixels have now.
//   - choose: returns the index of the color for a point of the lattice.
func (l *latticePalette) diffuse(frame *avutil.Frame, choose func(latticeSteps) int) {
	l.errors.clear()
	width := len(l.source)
	for y := range len(l.assigned) / width {
		assigned := l.assigned[y*width:][:width]
		if frame != nil {
			l.readRow(frame, y)
		} else {
			for x, i := range assigned {
				c := l.points.colors[i].color
				l.source[x] = [4]int32{int32(c[0]), int32(c[1]), int32(c[2]), int32(c[3])}
			}
		}
		// The direction changes for each row. Thus the errors do not always move to the same side.
		x, direction := 0, 1
		if y&1 != 0 {
			x, direction = width-1, -1
		}
		l.errors.next()
		for range width {
			color := l.errors.apply(x, l.source[x])
			i := choose(l.points.quantize(&color))
			assigned[x] = int32(i)
			l.errors.distribute(x, direction, color, l.points.colors[i].color)
			x += direction
		}
	}
}

// reduce removes the unnecessary colors, and it selects the new colors of the pixels.
//
// Parameters:
//   - frame: the picture.
func (l *latticePalette) reduce(frame *avutil.Frame) {
	points := &l.points
	if l.refine == refineBatched {
		l.reduceBatches(frame)
		return
	}
	points.reduce(l.limit)
	switch l.refine {
	case refineFull:
		l.diffuse(frame, points.resolve)
	case refineResidual:
		l.diffuse(nil, points.resolve)
	default:
		for i, color := range l.assigned {
			if !points.colors[color].live {
				l.assigned[i] = int32(points.resolve(points.colors[color].point))
			}
		}
	}
}

// reduceBatches removes a half of the unnecessary colors. Then it converts the picture again, and counts the pixels of the
// other colors. It repeats this until there are sufficiently few colors.
//
// Parameters:
//   - frame: the picture.
func (l *latticePalette) reduceBatches(frame *avutil.Frame) {
	points := &l.points
	for live := len(points.colors); live > l.limit; {
		points.reduce(l.limit + (live-l.limit)/2)
		for _, i := range points.live {
			points.colors[i].count = 0
		}
		l.diffuse(frame, func(point latticeSteps) int {
			i := points.resolve(point)
			points.colors[i].count++
			return i
		})
		live = 0
		for _, i := range points.live {
			if color := &points.colors[i]; color.count == 0 {
				color.live = false
			} else {
				live++
			}
		}
	}
}

// selectSlots selects an index of the palette for each live color. A color gets the index that had the same or an almost
// equal color in the previous picture. Thus a video codec needs fewer bits. The other indexes keep their colors.
func (l *latticePalette) selectSlots() {
	var claimed [paletteSize]bool
	previous := l.previous
	var remaining []*latticeColor
	claim := func(color *latticeColor, slot int) {
		claimed[slot], color.slot = true, uint8(slot)
		l.previous[slot] = packColor(color.color)
	}
search:
	for i := range l.points.colors {
		color := &l.points.colors[i]
		if !color.live {
			continue
		}
		packed := packColor(color.color)
		for slot, p := range &previous {
			if p == packed && !claimed[slot] {
				claim(color, slot)
				continue search
			}
		}
		remaining = append(remaining, color)
	}
	for _, color := range remaining {
		best, least := 0, math.MaxInt
		for slot, p := range &previous {
			if claimed[slot] {
				continue
			}
			old := [4]uint8{uint8(p >> 16), uint8(p >> 8), uint8(p), uint8(p >> 24)}
			if d := squaredDistance(old, color.color); d < least {
				best, least = slot, d
			}
		}
		claim(color, best)
	}
}

// packColor returns the number of a color in a palette.
//
// Parameters:
//   - color: the red, green, blue and alpha.
func packColor(color [4]uint8) uint32 {
	return uint32(color[3])<<24 | uint32(color[0])<<16 | uint32(color[1])<<8 | uint32(color[2])
}

// errorRows has the errors for the current row and for the next row. There is one unused pixel at each end of a row.
type errorRows struct{ current, below [][4]int32 }

// newErrorRows returns rows without errors.
//
// Parameters:
//   - width: the number of pixels in a row.
func newErrorRows(width int) errorRows {
	return errorRows{make([][4]int32, width+2), make([][4]int32, width+2)}
}

// clear removes all errors.
func (e *errorRows) clear() {
	clear(e.current)
	clear(e.below)
}

// next starts a row.
func (e *errorRows) next() {
	e.current, e.below = e.below, e.current
	clear(e.below)
}

// apply returns a color with the errors of the pixels before it.
//
// Parameters:
//   - x: the position of the pixel.
//   - color: the color of the pixel.
func (e *errorRows) apply(x int, color [4]int32) [4]int32 {
	errors := &e.current[x+1]
	for i := range color {
		color[i] = min(max(color[i]+(errors[i]+8)>>4, 0), 255)
	}
	return color
}

// distribute adds the error of a pixel to the next pixels.
//
// Parameters:
//   - x: the position of the pixel.
//   - direction: the value 1 is for a row from left to right. The value -1 is for the opposite direction.
//   - want: the correct color.
//   - got: the color of the palette.
func (e *errorRows) distribute(x, direction int, want [4]int32, got [4]uint8) {
	ahead := &e.current[x+1+direction]
	back, below, front := &e.below[x+1-direction], &e.below[x+1], &e.below[x+1+direction]
	for i := range want {
		difference := want[i] - int32(got[i])
		ahead[i] += difference * 7
		back[i] += difference * 3
		below[i] += difference * 5
		front[i] += difference
	}
}

// ditherPatterns has the numbers to add to the components. The patterns are squares that repeat.
type ditherPatterns struct {
	shift  int // The base-2 logarithm of the width.
	values [][4]int32
}

// at returns the numbers for a pixel.
//
// Parameters:
//   - x, y: the position of the pixel.
func (d *ditherPatterns) at(x, y int) *[4]int32 {
	mask := 1<<d.shift - 1
	return &d.values[y&mask<<d.shift|x&mask]
}

// orderedPatterns returns patterns with 8x8 pixels. The patterns of the components are different, which keeps the
// brightness almost constant.
//
// Parameters:
//   - density: the number of lattice steps.
func orderedPatterns(density int) ditherPatterns {
	// The lattice repeats after two steps.
	strength := 2 * float32(255) / float32(density)
	value := func(x, y int) int32 {
		return roundEven((float32(swscale.OrderedDither(x, y)) + 0.5 - 32) / 64 * strength)
	}
	d := ditherPatterns{3, make([][4]int32, 64)}
	for i := range d.values {
		x, y := i&7, i>>3
		d.values[i] = [4]int32{value(x, y), value(x+1, y), value(x, y^7), value(x+1, y^7)}
	}
	return d
}

// noisePatterns returns patterns with 64x64 pixels of blue noise. The axes of the noise follow the lattice. Thus the mean
// color is correct, and the noise is small.
//
// Parameters:
//   - density: the number of lattice steps.
//   - components: the number of components.
func noisePatterns(density, components int) ditherPatterns {
	step := float32(255) / float32(density)
	var noises [4]*[noiseArea]uint16
	for i := range components {
		noises[i] = blueNoise(0xb1de + uint32(i))
	}
	d := ditherPatterns{noiseShift, make([][4]int32, noiseArea)}
	for i := range d.values {
		var v [4]float32
		for n := range components {
			v[n] = (float32(noises[n][i]) + 0.5) / noiseArea
		}
		change := [4]int32{roundEven(step * (v[0] + v[1] - 1)), roundEven(step * (v[0] - v[1]))}
		if components == 4 {
			change[2], change[3] = roundEven(step*(v[2]+v[3]-1)), roundEven(step*(v[2]-v[3]))
		} else {
			change[2] = roundEven(step * (v[2] + v[2] - 1))
		}
		d.values[i] = change
	}
	return d
}
