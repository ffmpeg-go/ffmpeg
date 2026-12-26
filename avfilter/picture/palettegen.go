// a filter that finds the best palette for a video
// Copyright (c) 2015 Stupeflix
// Copyright (c) 2022 Clément Bœsch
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

// Ported to Go from libavfilter/vf_palettegen.c in FFmpeg 9.1.

package picture

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "palettegen", Description: "Find the optimal palette for a given stream.",
		Options: []string{"max_colors", "reserve_transparent", "transparency_color", "stats_mode"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			g := &paletteGenerator{
				FormatFilter: pixels.NewFormatFilter(c, "rgb32"), limit: o.Int("max_colors", 256, 2, 256),
				reserve:      o.Bool("reserve_transparent", true),
				transparency: avutil.Option(o, "transparency_color", [4]uint8{0, 255, 0, 255}, avutil.ParseColor),
				mode: avutil.Choice(o, "stats_mode", paletteFull, map[string]paletteMode{
					"full": paletteFull, "diff": paletteChanges, "single": paletteSingle,
				}),
			}
			if g.reserve {
				g.limit--
			}
			if g.limit < 2 {
				return nil, errors.New("a palette with two colors is only possible without a transparent color")
			}
			return g, nil
		},
	})
}

// paletteMode selects the pixels for the palette.
type paletteMode int

const (
	paletteFull    paletteMode = iota // All pixels of all frames.
	paletteChanges                    // The first frame, and the pixels that are different in the next frame.
	paletteSingle                     // The pixels of one frame. The filter makes a palette for each frame.
)

// paletteGenerator counts the colors of a video and makes a palette with the median cut algorithm. The algorithm starts
// with one group of colors. It cuts the group with the largest error into two parts until there are sufficient groups.
type paletteGenerator struct {
	pixels.FormatFilter
	limit        int // The largest number of colors, without the transparent color.
	reserve      bool
	transparency [4]uint8
	mode         paletteMode
	positions    colorMap      // The position of each color in the slice colors, plus one.
	colors       []colorUse    // The colors in the order of their first use.
	previous     *avutil.Frame // For the comparison of two frames.
	done         bool          // The palette for all frames is sent.
}

// colorUse is a color, and the number of its pixels.
type colorUse struct {
	color oklab
	list  uint16 // The position in the hash table of FFmpeg. It decides the order of colors that are almost equal.
	count int64
	key   uint64 // The components in the order for the sort, from the most to the least significant bits.
}

// colorGroup is a number of colors that become one color of the palette.
type colorGroup struct {
	colors []colorUse
	weight int64    // The number of pixels.
	mean   oklab    // The mean color.
	axes   [3]uint8 // The axes of the color space. The one with the largest error is first.
	score  int64    // The largest error.
}

// ConfigureOutput implements [avfilter.OutputConfigurer]. The output has one pixel for each color.
func (g *paletteGenerator) ConfigureOutput(out *avfilter.Link) error {
	out.Width, out.Height, out.SampleAspect = 16, 16, avutil.Rational{Num: 1, Den: 1}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (g *paletteGenerator) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if frame.Color.Transfer != avutil.TransferUnspecified && frame.Color.Transfer != avutil.TransferIEC6196621 {
		g.Context.Log("the input is not in sRGB, thus the colors are possibly incorrect")
	}
	if g.previous != nil {
		g.countChanges(g.previous, frame)
		g.previous.Release()
		g.previous = nil
	} else {
		g.countChanges(frame, nil)
	}
	if g.mode == paletteChanges {
		g.previous = frame
		return nil
	}
	pts := frame.PTS
	frame.Release()
	if g.mode != paletteSingle {
		return nil
	}
	return g.send(pts)
}

// RequestFrame implements [avfilter.Requester].
func (g *paletteGenerator) RequestFrame(*avfilter.Link) error {
	err := g.Context.Inputs[0].RequestFrame()
	if err == io.EOF && !g.done && g.mode != paletteSingle && len(g.colors) > 0 {
		g.done = true
		return g.send(0)
	}
	return err
}

// Close implements [avfilter.Closer].
func (g *paletteGenerator) Close() {
	if g.previous != nil {
		g.previous.Release()
		g.previous = nil
	}
}

// countChanges counts the colors of a picture.
//
// Parameters:
//   - frame: the picture.
//   - other: the function ignores the pixels that are the same in this picture. If it is nil, the function counts all
//     pixels.
func (g *paletteGenerator) countChanges(frame, other *avutil.Frame) {
	// Pixels near each other frequently have the same color. Thus the function keeps the last color.
	last, lastColor := -1, uint32(0)
	for y := range frame.Height {
		row, compared := pixels.PlaneRow[uint32](frame, 0, y, frame.Width), []uint32(nil)
		if other != nil {
			compared = pixels.PlaneRow[uint32](other, 0, y, frame.Width)
		}
		for x, color := range row {
			if compared != nil && compared[x] == color {
				continue
			}
			if last < 0 || color != lastColor {
				position := g.positions.find(color)
				if *position == 0 {
					g.colors = append(g.colors, colorUse{color: toOKLab(color), list: uint16(hashColor(color) & (1<<15 - 1))})
					*position = uint32(len(g.colors))
				}
				last, lastColor = int(*position-1), color
			}
			g.colors[last].count++
		}
	}
}

// send makes the palette from the counted colors, and sends it. Then the filter can count new colors.
//
// Parameters:
//   - pts: the time of the palette.
func (g *paletteGenerator) send(pts int64) error {
	colors := g.colors
	g.colors, g.positions = nil, colorMap{}
	slices.SortStableFunc(colors, func(a, b colorUse) int { return cmp.Compare(a.list, b.list) })
	palette := g.cut(colors)
	link := g.Context.Outputs[0]
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	out.PTS = pts
	ratio, extra := float64(len(palette))/float64(len(colors)), ""
	out.Metadata.Set("lavfi.color_quant_ratio", fmt.Sprintf("%f", ratio))
	if g.reserve {
		extra = "(+1)"
	}
	g.Context.Log("%d%s colors generated out of %d colors; ratio=%f", len(palette), extra, len(colors), ratio)

	for y := range out.Height {
		for x, row := 0, pixels.PlaneRow[uint32](out, 0, y, out.Width); x < len(row); x++ {
			row[x] = palette[min(y*out.Width+x, len(palette)-1)]
		}
	}
	if g.reserve {
		c := g.transparency
		pixels.PlaneRow[uint32](out, 0, 15, 16)[15] = uint32(c[0])<<16 | uint32(c[1])<<8 | uint32(c[2])
	}
	return link.Push(out)
}

// cut returns the colors of the palette, from the smallest to the largest number.
//
// Parameters:
//   - colors: all colors of the video. The function changes their order.
func (g *paletteGenerator) cut(colors []colorUse) []uint32 {
	groups := []colorGroup{newColorGroup(colors)}
	for len(groups) < g.limit {
		selected := -1
		for i := range groups {
			if len(groups[i].colors) > 1 && (selected < 0 || groups[i].score > groups[selected].score) {
				selected = i
			}
		}
		if selected < 0 {
			break
		}
		first, second := groups[selected].split()
		groups[selected] = first
		groups = append(groups, second)
	}
	palette := make([]uint32, len(groups))
	for i := range groups {
		palette[i] = 0xff000000 | groups[i].mean.sRGB()
	}
	slices.Sort(palette)
	return palette
}

// newColorGroup calculates the properties of a group.
//
// Parameters:
//   - colors: the colors.
func newColorGroup(colors []colorUse) colorGroup {
	g := colorGroup{colors: colors, axes: [3]uint8{0, 1, 2}}
	var sums, errors [3]int64
	for i := range colors {
		c := &colors[i]
		for j, v := range c.color {
			sums[j] += int64(v) * c.count
		}
		g.weight += c.count
	}
	for i, sum := range sums {
		g.mean[i] = int32(sum / g.weight)
	}
	for i := range colors {
		c := &colors[i]
		for j, v := range c.color {
			difference := int64(v - g.mean[j])
			errors[j] += difference * difference * c.count
		}
	}
	slices.SortStableFunc(g.axes[:], func(a, b uint8) int { return cmp.Compare(errors[b], errors[a]) })
	g.score = errors[g.axes[0]]
	return g
}

// split cuts the group at its median into two groups.
func (g *colorGroup) split() (first, second colorGroup) {
	for i := range g.colors {
		c := &g.colors[i]
		c.key = 0
		for _, axis := range g.axes {
			c.key = c.key<<18 | uint64(c.color[axis]+1<<17) // Each component is between -65535 and 65535.
		}
	}
	slices.SortStableFunc(g.colors, func(a, b colorUse) int { return cmp.Compare(a.key, b.key) })
	median, weight, last := (g.weight+1)/2, int64(0), 0
	for ; last < len(g.colors)-2; last++ {
		if weight += g.colors[last].count; weight > median {
			break
		}
	}
	return newColorGroup(g.colors[:last+1]), newColorGroup(g.colors[last+1:])
}
