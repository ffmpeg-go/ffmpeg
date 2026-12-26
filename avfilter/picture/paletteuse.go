// a filter that converts a video to the colors of a palette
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

// Ported to Go from libavfilter/vf_paletteuse.c in FFmpeg 9.1.

package picture

import (
	"bytes"
	"cmp"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/avsort"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "paletteuse", Description: "Use a palette to downsample an input video stream.",
		Options: []string{"dither", "bayer_scale", "diff_mode", "new", "alpha_threshold"},
		Inputs:  []avfilter.Pad{{Name: "default", Type: avutil.MediaVideo}, {Name: "palette", Type: avutil.MediaVideo}},
		Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			p := &paletteUser{context: c}
			dither := o.NamedInt("dither", 5, 0, 8, map[string]int{
				"bayer": 1, "heckbert": 2, "floyd_steinberg": 3, "sierra2": 4, "sierra2_4a": 5, "sierra3": 6, "burkes": 7, "atkinson": 8,
			})
			scale := o.Int("bayer_scale", 2, 0, 5)
			if dither == 1 {
				p.pattern = bayerPattern(scale)
			}
			p.diffusion = diffusions[dither]
			p.onlyChanges = o.NamedInt("diff_mode", 0, 0, 1, map[string]int{"rectangle": 1}) == 1
			p.eachPalette = o.Bool("new", false)
			p.palette.threshold = uint32(o.Int("alpha_threshold", 128, 0, 255))
			return p, nil
		},
	})
}

// paletteUser replaces each pixel with the nearest color of a palette.
type paletteUser struct {
	avfilter.Synchronizer
	context     *avfilter.Context
	pattern     *[64]int       // The numbers to add to the pixels of each square with 8x8 pixels, or nil.
	diffusion   errorDiffusion // The distribution of the errors to the next pixels.
	onlyChanges bool           // Convert only the rectangle that is different from the previous picture.
	eachPalette bool           // Read the palette again for each picture.
	palette     nearestColors
	loaded      bool

	previousIn, previousOut *avutil.Frame // For the comparison with the previous picture.
}

// errorDiffusion tells how a pixel divides its error between the next pixels. This hides the steps between the colors.
type errorDiffusion struct {
	shift   int // The base-2 logarithm of the number of parts.
	targets []diffusionTarget
}

// diffusionTarget is a pixel that gets a part of the error.
type diffusionTarget struct{ right, down, parts int }

// diffusions are the values of the option "dither". The first two values do not use the errors.
var diffusions = [...]errorDiffusion{
	{}, {},
	{3, []diffusionTarget{{1, 0, 3}, {0, 1, 3}, {1, 1, 2}}},
	{4, []diffusionTarget{{1, 0, 7}, {-1, 1, 3}, {0, 1, 5}, {1, 1, 1}}},
	{4, []diffusionTarget{{1, 0, 4}, {2, 0, 3}, {-2, 1, 1}, {-1, 1, 2}, {0, 1, 3}, {1, 1, 2}, {2, 1, 1}}},
	{2, []diffusionTarget{{1, 0, 2}, {-1, 1, 1}, {0, 1, 1}}},
	{5, []diffusionTarget{
		{1, 0, 5}, {2, 0, 3}, {-2, 1, 2}, {-1, 1, 4}, {0, 1, 5}, {1, 1, 4}, {2, 1, 2}, {-1, 2, 2}, {0, 2, 3}, {1, 2, 2},
	}},
	{5, []diffusionTarget{{1, 0, 8}, {2, 0, 4}, {-2, 1, 2}, {-1, 1, 4}, {0, 1, 8}, {1, 1, 4}, {2, 1, 2}}},
	{3, []diffusionTarget{{1, 0, 1}, {2, 0, 1}, {-1, 1, 1}, {0, 1, 1}, {1, 1, 1}, {0, 2, 1}}},
}

// bayerPattern returns the numbers for a Bayer pattern.
//
// Parameters:
//   - scale: the strength of the pattern. The value 0 gives the strongest pattern.
func bayerPattern(scale int) *[64]int {
	var pattern [64]int
	for p := range pattern {
		q := p ^ p>>3
		v := p&4>>2 | q&4>>1 | p&2<<1 | q&2<<2 | p&1<<4 | q&1<<5
		pattern[p] = v>>scale - 1<<(5-scale)
	}
	return &pattern
}

// Negotiate implements [avfilter.Negotiator].
func (p *paletteUser) Negotiate() error {
	colors := avfilter.NewList(avfilter.PixelFormatsByName("rgb32")...)
	for _, in := range p.context.Inputs {
		in.To.PixelFormats = colors
	}
	p.context.Outputs[0].From.PixelFormats = avfilter.NewList(avutil.PixelFormatPAL8)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *paletteUser) ConfigureOutput(out *avfilter.Link) error {
	main, palette := p.context.Inputs[0], p.context.Inputs[1]
	if palette.Width*palette.Height != paletteSize {
		return fmt.Errorf("the palette must have %d pixels, and its size is %dx%d", paletteSize, palette.Width, palette.Height)
	}
	out.Width, out.Height, out.TimeBase = main.Width, main.Height, main.TimeBase
	return p.Start(p.context, avfilter.SyncOptions{RepeatLast: true}, p.convert,
		avfilter.SyncInput{Level: 2, Before: avfilter.ExtensionStop, After: avfilter.ExtensionInfinity},
		avfilter.SyncInput{Level: 1, Before: avfilter.ExtensionInfinity, After: avfilter.ExtensionInfinity})
}

// convert sends one picture to the output.
func (p *paletteUser) convert() error {
	main, palette := p.TakePair()
	defer main.Release()
	if !p.loaded || p.eachPalette {
		p.palette.load(palette)
		p.loaded = true
	}
	out, err := p.context.Outputs[0].NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(main)
	copy(avutil.View[uint32](out.Data[1]), p.palette.colors[:])

	area := pixelArea{0, 0, main.Width, main.Height}
	if p.onlyChanges {
		if p.previousIn != nil {
			area = changedArea(p.previousIn, main)
			copyOutside(out, p.previousOut, area)
		}
		p.releasePrevious()
		p.previousIn, p.previousOut = main.Share(), out.Share()
	}
	if p.diffusion.targets != nil { // The errors change the pixels of the input.
		if err := main.MakeWritable(); err != nil {
			out.Release()
			return err
		}
	}
	// The previous output shares the memory. Thus the conversion can write to it.
	p.fill(out, main, area)
	return p.context.Outputs[0].Push(out)
}

// releasePrevious releases the pictures for the comparison.
func (p *paletteUser) releasePrevious() {
	if p.previousIn != nil {
		p.previousIn.Release()
		p.previousOut.Release()
		p.previousIn, p.previousOut = nil, nil
	}
}

// Close implements [avfilter.Closer].
func (p *paletteUser) Close() {
	p.releasePrevious()
	p.Synchronizer.Close()
}

// pixelArea is a rectangle of pixels. The right and the bottom side are not in the area.
type pixelArea struct{ left, top, right, bottom int }

// changedArea returns the smallest rectangle with all pixels that are different. It has at least one pixel.
//
// Parameters:
//   - a, b: the pictures.
func changedArea(a, b *avutil.Frame) pixelArea {
	area := pixelArea{0, 0, a.Width, a.Height}
	first, second := pixels.PlaneRows(a)[0], pixels.PlaneRows(b)[0]
	same := func(y int) bool { return bytes.Equal(first.Row(y), second.Row(y)) }
	for area.top < area.bottom-1 && same(area.top) {
		area.top++
	}
	for area.top < area.bottom-1 && same(area.bottom-1) {
		area.bottom--
	}
	sameColumn := func(x int) bool {
		for y := area.top; y < area.bottom; y++ {
			if !bytes.Equal(first.Row(y)[4*x:][:4], second.Row(y)[4*x:][:4]) {
				return false
			}
		}
		return true
	}
	for area.left < area.right-1 && sameColumn(area.left) {
		area.left++
	}
	for area.left < area.right-1 && sameColumn(area.right-1) {
		area.right--
	}
	return area
}

// copyOutside copies the pixels that are not in an area.
//
// Parameters:
//   - dst: receives the pixels.
//   - src: the picture with the pixels.
//   - area: the area that does not change.
func copyOutside(dst, src *avutil.Frame, area pixelArea) {
	from, to := pixels.PlaneRows(src)[0], pixels.PlaneRows(dst)[0]
	for y := range to.Height {
		if y < area.top || y >= area.bottom {
			copy(to.Row(y), from.Row(y))
			continue
		}
		copy(to.Row(y)[:area.left], from.Row(y))
		copy(to.Row(y)[area.right:], from.Row(y)[area.right:])
	}
}

// fill converts the pixels of an area.
//
// Parameters:
//   - out: receives the indexes of the colors.
//   - in: the picture. The function changes its pixels if it distributes the errors.
//   - area: the area.
func (p *paletteUser) fill(out, in *avutil.Frame, area pixelArea) {
	for y := area.top; y < area.bottom; y++ {
		dst, src := pixels.PlaneRow[uint8](out, 0, y, out.Width), pixels.PlaneRow[uint32](in, 0, y, in.Width)
		switch {
		case p.diffusion.targets != nil:
			p.diffuseRow(dst, in, y, area)
		case p.pattern != nil:
			for x := area.left; x < area.right; x++ {
				change := p.pattern[y&7<<3|x&7]
				dst[x] = p.palette.nearest(addToColor(src[x], change, change, change))
			}
		default:
			for x := area.left; x < area.right; x++ {
				dst[x] = p.palette.nearest(src[x])
			}
		}
	}
}

// diffuseRow converts one row, and it adds the errors to the next pixels.
//
// Parameters:
//   - dst: receives the indexes of the colors.
//   - in: the picture.
//   - y: the index of the row.
//   - area: the pixels to convert. Only these pixels get a part of the errors.
func (p *paletteUser) diffuseRow(dst []uint8, in *avutil.Frame, y int, area pixelArea) {
	// The rows of all targets.
	var rows [3][]uint32
	for i := range min(len(rows), area.bottom-y) {
		rows[i] = pixels.PlaneRow[uint32](in, 0, y+i, in.Width)[area.left:area.right]
	}
	dst, round := dst[area.left:area.right], 1<<p.diffusion.shift-1
	for x := range dst {
		color := rows[0][x]
		index := p.palette.nearest(color)
		dst[x] = index
		selected := p.palette.colors[index]
		if (color^selected)&0xffffff == 0 || int(index) == p.palette.transparent {
			continue
		}
		red := int(color>>16&255) - int(selected>>16&255)
		green := int(color>>8&255) - int(selected>>8&255)
		blue := int(color&255) - int(selected&255)
		for _, target := range p.diffusion.targets {
			// A row that does not exist has no elements.
			row, at := rows[target.down], x+target.right
			if uint(at) >= uint(len(row)) {
				continue
			}
			// The shift must round to zero, as a division does.
			part := func(v int) int {
				v *= target.parts
				return (v + v>>63&round) >> p.diffusion.shift
			}
			row[at] = addToColor(row[at], part(red), part(green), part(blue))
		}
	}
}

// addToColor adds numbers to the components of a color. The alpha does not change.
//
// Parameters:
//   - color: the color.
//   - red, green, blue: the numbers.
func addToColor(color uint32, red, green, blue int) uint32 {
	return color&0xff000000 | uint32(pixels.ClipUint8(int(color>>16&255)+red))<<16 |
		uint32(pixels.ClipUint8(int(color>>8&255)+green))<<8 | uint32(pixels.ClipUint8(int(color&255)+blue))
}

// paletteSize is the number of colors in a palette.
const paletteSize = 256

// nearestColors finds the nearest color of a palette. It uses a tree, where each node divides the color space into two
// parts, and it keeps the results.
type nearestColors struct {
	colors      [paletteSize]uint32
	transparent int    // The index of the transparent color, or -1.
	threshold   uint32 // A color with a smaller alpha is transparent.
	nodes       []paletteNode
	known       colorMap // The index of the nearest color for each color, plus one.
}

// paletteNode is a node of the tree.
type paletteNode struct {
	color       oklab
	index       uint8
	axis        int // The component that divides the space.
	left, right int // The nodes with smaller and with larger components, or -1.
}

// load reads a palette.
//
// Parameters:
//   - frame: the picture with the palette.
func (n *nearestColors) load(frame *avutil.Frame) {
	*n = nearestColors{threshold: n.threshold, transparent: -1}
	for y := range frame.Height {
		copy(n.colors[y*frame.Width:], pixels.PlaneRow[uint32](frame, 0, y, frame.Width))
	}
	for i, color := range n.colors {
		if color>>24 < n.threshold {
			n.transparent = i
		}
	}
	// The transparent color moves to the end, and the other colors get a fixed order.
	visible := n.colors[:]
	if n.transparent >= 0 {
		visible = visible[:paletteSize-1]
		n.colors[n.transparent], n.colors[paletteSize-1] = n.colors[paletteSize-1], n.colors[n.transparent]
		n.transparent = paletteSize - 1
	}
	slices.SortStableFunc(visible, func(a, b uint32) int { return cmp.Compare(a&0xffffff, b&0xffffff) })

	candidates := make([]paletteNode, 0, paletteSize)
	for i, color := range n.colors {
		if (i == 0 || color != n.colors[i-1]) && color>>24 == 255 {
			candidates = append(candidates, paletteNode{color: toOKLab(color), index: uint8(i)})
		}
	}
	n.insert(candidates)
}

// insert makes a part of the tree. It returns the index of the first node, or -1 if there are no colors.
//
// Parameters:
//   - candidates: the colors for this part, in the order of the palette.
func (n *nearestColors) insert(candidates []paletteNode) int {
	if len(candidates) == 0 {
		return -1
	}
	low, high := oklab{0xffff, 0xffff, 0xffff}, oklab{-0xffff, -0xffff, -0xffff}
	for i := range candidates {
		for j, v := range candidates[i].color {
			low[j], high[j] = min(low[j], v), max(high[j], v)
		}
	}
	// The longest axis divides the colors. If two axes have the same length, the first one has priority.
	axis := 0
	for i := range low {
		if high[i]-low[i] > high[axis]-low[axis] {
			axis = i
		}
	}
	sorted := slices.Clone(candidates)
	avsort.Quick(sorted, func(a, b paletteNode) int { return cmp.Compare(a.color[axis], b.color[axis]) })
	node := sorted[len(sorted)/2]
	node.axis = axis
	at := len(n.nodes)
	n.nodes = append(n.nodes, node)

	var smaller, larger []paletteNode
	for _, c := range candidates {
		switch {
		case c.index == node.index:
		case c.color[axis] <= node.color[axis]:
			smaller = append(smaller, c)
		default:
			larger = append(larger, c)
		}
	}
	left := n.insert(smaller)
	right := n.insert(larger)
	n.nodes[at].left, n.nodes[at].right = left, right
	return at
}

// nearest returns the index of the nearest color.
//
// Parameters:
//   - color: the color.
func (n *nearestColors) nearest(color uint32) uint8 {
	if color>>24 < n.threshold && n.transparent >= 0 {
		return uint8(n.transparent)
	}
	known := n.known.find(color)
	if *known == 0 {
		*known = uint32(n.search(color)) + 1
	}
	return uint8(*known - 1)
}

// search finds the nearest color in the tree.
//
// Parameters:
//   - color: the color.
func (n *nearestColors) search(color uint32) uint8 {
	if len(n.nodes) == 0 {
		return 0
	}
	// All colors of the tree are opaque. Thus a transparent color has the same distance to all of them.
	if color>>24 < n.threshold {
		return n.nodes[0].index
	}
	s := nearestSearch{n.nodes, toOKLab(color), 0, math.MaxInt32}
	s.visit(0)
	return n.nodes[s.best].index
}

// nearestSearch is the state of a search in the tree.
type nearestSearch struct {
	nodes    []paletteNode
	target   oklab
	best     int
	distance int64 // The square of the distance to the best color.
}

// visit examines a node and the nodes below it.
//
// Parameters:
//   - at: the index of the node.
func (s *nearestSearch) visit(at int) {
	node, distance := &s.nodes[at], int64(0)
	for i, v := range node.color {
		difference := int64(s.target[i] - v)
		distance += difference * difference
	}
	if distance = min(distance, math.MaxInt32-1); distance < s.distance {
		s.best, s.distance = at, distance
	}
	across := int64(s.target[node.axis] - node.color[node.axis])
	near, far := node.left, node.right
	if across > 0 {
		near, far = far, near
	}
	if near >= 0 {
		s.visit(near)
	}
	if far >= 0 && across*across < s.distance {
		s.visit(far)
	}
}
