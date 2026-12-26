// filters that show how frequently each value occurs in a picture
// Copyright (c) 2012-2019 Paul B Mahol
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

// Ported to Go from libavfilter/vf_histogram.c in FFmpeg 9.1.

package picture

import (
	"math"
	"slices"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/libm"
	"github.com/ffmpeg-go/ffmpeg/internal/pixels"
)

func init() {
	common := []string{"display_mode", "levels_mode", "components", "bgopacity"}
	aliases := map[string]string{
		"d": "display_mode", "m": "levels_mode", "c": "components", "f": "fgopacity", "b": "bgopacity", "l": "colors_mode",
		"w": "width", "e": "envelope", "ec": "ecolor",
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "histogram", Description: "Compute and draw a histogram.",
		Options: slices.Concat([]string{"level_height", "scale_height"}, common[:3], []string{"fgopacity", "bgopacity", "colors_mode"}),
		Aliases: aliases, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			h := &levelGraph{levelCounter: newLevelCounter(c, o, 0.5), height: o.Int("level_height", 200, 50, 2048), scale: o.Int("scale_height", 12, 0, 40)}
			h.colors = o.NamedInt("colors_mode", 0, 0, len(histogramColors)-1, map[string]int{
				"whiteonblack": 0, "blackonwhite": 1, "whiteongray": 2, "blackongray": 3, "coloronblack": 4, "coloronwhite": 5, "colorongray": 6,
				"blackoncolor": 7, "whiteoncolor": 8, "grayoncolor": 9,
			})
			h.opacity = uint8(float32(o.Float("fgopacity", float64(float32(0.7)), 0, 1)) * 255)
			return h, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "thistogram", Description: "Compute and draw a temporal histogram.",
		Options: slices.Concat([]string{"width"}, common, []string{"envelope", "ecolor", "slide"}),
		Aliases: aliases, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &temporalHistogram{
				levelCounter: newLevelCounter(c, o, 0.9), width: o.Int("width", 0, 0, 8192), envelope: o.Bool("envelope", false),
				color: avutil.Option(o, "ecolor", [4]uint8{255, 215, 0, 255}, avutil.ParseColor),
				slide: avutil.Choice(o, "slide", slideReplace, map[string]slideMode{
					"frame": slideFrame, "replace": slideReplace, "scroll": slideScroll, "rscroll": slideReverse, "picture": slidePicture,
					"0": slideFrame, "1": slideReplace, "2": slideScroll, "3": slideReverse, "4": slidePicture,
				}),
			}, nil
		},
	})
}

// displayMode tells where the graphs of the components are.
type displayMode int

const (
	displayOverlay displayMode = iota // All graphs have the same position.
	displayParade                     // The graphs are side by side.
	displayStack                      // The graphs are one below the other.
)

// levelCounter is the common part of the filters that show the number of pixels for each value.
type levelCounter struct {
	context     *avfilter.Context
	display     displayMode
	logarithmic bool
	components  int   // The components to show. Each component has one bit.
	opacity     uint8 // The alpha of the background.
	counts      []int32
	unit        int // The factor from a color with 8 bits to a color of the output.
}

// newLevelCounter reads the common options.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
//   - opacity: the default value for the opacity of the background.
func newLevelCounter(c *avfilter.Context, o *avutil.Options, opacity float32) levelCounter {
	return levelCounter{
		context: c, components: o.Int("components", 7, 1, 15),
		display: avutil.Choice(o, "display_mode", displayStack, map[string]displayMode{
			"overlay": displayOverlay, "parade": displayParade, "stack": displayStack, "0": displayOverlay, "1": displayParade, "2": displayStack,
		}),
		logarithmic: o.NamedInt("levels_mode", 0, 0, 1, map[string]int{"linear": 0, "logarithmic": 1}) == 1,
		opacity:     uint8(float32(o.Float("bgopacity", float64(opacity), 0, 1)) * 255),
	}
}

// histogramOutputs are the output formats for YUV and for RGB with each depth.
var histogramOutputs = [2]map[int]string{
	{8: "yuva444p yuv444p", 9: "yuva444p9 yuv444p9", 10: "yuva444p10 yuv444p10", 12: "yuva444p12 yuv444p12"},
	{8: "gbrap gbrp", 9: "gbrp9", 10: "gbrp10 gbrap10", 12: "gbrp12 gbrap12"},
}

// Negotiate implements [avfilter.Negotiator]. The output has the depth of the input. Thus the filter waits until all formats of the
// input have the same depth.
func (l *levelCounter) Negotiate() error {
	in := l.context.Inputs[0]
	if in.From.PixelFormats == nil || len(in.From.PixelFormats.Values()) == 0 {
		return avfilter.ErrAgain
	}
	if in.To.PixelFormats == nil {
		in.To.PixelFormats = avfilter.NewList(avfilter.PixelFormatsByName("yuva420p yuv420p yuvj420p yuva422p yuv422p yuvj422p yuv411p yuvj411p yuv440p " +
			"yuv410p yuva444p yuv444p yuvj444p yuv420p9 yuv422p9 yuv444p9 yuva420p9 yuva422p9 yuva444p9 yuv420p10 yuv422p10 yuv444p10 yuva420p10 " +
			"yuva422p10 yuva444p10 yuv420p12 yuv422p12 yuv444p12 yuv440p12 yuva422p12 yuva444p12 gbrap gbrp gbrp9 gbrp10 gbrap10 gbrp12 gbrap12 gray")...)
	}
	outputs := ""
	for _, f := range in.From.PixelFormats.Values() {
		d := f.Descriptor()
		names := histogramOutputs[bit(d.Flags&avutil.PixelRGB != 0)][d.Component[0].Depth]
		if names == "" || outputs != "" && names != outputs {
			return avfilter.ErrAgain
		}
		outputs = names
	}
	l.context.Outputs[0].From.PixelFormats = avfilter.NewList(avfilter.PixelFormatsByName(outputs)...)
	return nil
}

// bit returns 1 if a condition is true.
//
// Parameters:
//   - condition: the condition.
func bit(condition bool) int {
	if condition {
		return 1
	}
	return 0
}

// configure prepares the counters and sets the size of the output.
//
// Parameters:
//   - out: the output.
//   - width, height: the size of the graph of one component.
func (l *levelCounter) configure(out *avfilter.Link, width, height int) {
	d := l.context.Inputs[0].PixelFormat.Descriptor()
	l.counts = make([]int32, l.size())
	l.unit = l.size() / 256
	graphs := 0
	for i := range d.Components {
		graphs += l.components >> i & 1
	}
	out.Width, out.Height = width, height
	switch l.display {
	case displayParade:
		out.Width *= max(graphs, 1)
	case displayStack:
		out.Height *= max(graphs, 1)
	}
	out.SampleAspect = avutil.Rational{Num: 1, Den: 1}
}

// size returns the number of different values in the input.
func (l *levelCounter) size() int {
	return 1 << l.context.Inputs[0].PixelFormat.Descriptor().Component[0].Depth
}

// clear fills a picture with the color of the background.
//
// Parameters:
//   - frame: the picture.
//   - color: the color for each component.
func (l *levelCounter) clear(frame *avutil.Frame, color [4]uint8) {
	d := frame.PixelFormat.Descriptor()
	for i, c := range d.Component[:d.Components] {
		for y := range frame.Height {
			if c.Depth > 8 {
				fillRow(pixels.PlaneRow[uint16](frame, c.Plane, y, frame.Width), uint16(int(color[i])*l.unit))
			} else {
				fillRow(pixels.PlaneRow[uint8](frame, c.Plane, y, frame.Width), color[i])
			}
		}
	}
}

// each counts the values of each selected component.
//
// Parameters:
//   - frame: the picture.
//   - width, height: the distance between two graphs.
//   - draw: draws the graph of a plane. It gets the position and the largest number of pixels that have the same value.
func (l *levelCounter) each(frame *avutil.Frame, width, height int, draw func(plane, x, y int, largest int32)) {
	d := frame.PixelFormat.Descriptor()
	graph := 0
	for i, c := range d.Component[:d.Components] {
		if l.components>>i&1 == 0 {
			continue
		}
		clear(l.counts)
		planeWidth, planeHeight := pixels.PlaneSize(frame, c.Plane)
		for y := range planeHeight {
			if c.Depth > 8 {
				countValues(l.counts, pixels.PlaneRow[uint16](frame, c.Plane, y, planeWidth))
			} else {
				countValues(l.counts, pixels.PlaneRow[uint8](frame, c.Plane, y, planeWidth))
			}
		}
		x, y := 0, 0
		switch l.display {
		case displayParade:
			x = graph * width
		case displayStack:
			y = graph * height
		}
		draw(c.Plane, x, y, max(slices.Max(l.counts), 1))
		graph++
	}
}

// share returns the logarithm of a number of pixels, as a part of the logarithm of the largest number.
//
// Parameters:
//   - count, largest: the numbers.
func (l *levelCounter) share(count, largest int32) float64 {
	return libm.Log2(float64(count)+1) / libm.Log2(float64(largest)+1)
}

// graphTone is a type of color in a histogram.
type graphTone int

const (
	toneBlack graphTone = iota
	toneWhite
	toneGray
	toneBright // A different color for each component. Luma and alpha are white.
	toneDark   // A different color for each component. Luma and alpha are black.
)

// histogramColors are the tones of the graph and of the background for each value of the option colors_mode.
var histogramColors = [...]struct{ graph, background graphTone }{
	{toneWhite, toneBlack}, {toneBlack, toneWhite}, {toneWhite, toneGray}, {toneBlack, toneGray}, {toneBright, toneBlack},
	{toneDark, toneWhite}, {toneBright, toneGray}, {toneBlack, toneBright}, {toneWhite, toneDark}, {toneGray, toneDark},
}

// color returns the values of the four planes. The value for alpha is not correct.
//
// Parameters:
//   - plane: the plane of the component that the graph shows.
//   - isRGB: the output is RGB.
func (t graphTone) color(plane int, isRGB bool) (color [4]uint8) {
	if t == toneGray {
		return [4]uint8{127, 127, 127}
	}
	if t >= toneBright && isRGB && plane < 3 {
		color[plane] = 255
		return color
	}
	if t >= toneBright && (plane == 1 || plane == 2) {
		color = [4]uint8{127, 127, 127}
		color[plane] = 255
		return color
	}
	white := t == toneWhite || t == toneBright
	color[0] = uint8(255 * bit(white))
	if color[1], color[2] = 127, 127; isRGB {
		color[1], color[2] = color[0], color[0]
	}
	return color
}

// levelGraph shows a graph for each frame. The horizontal position is the value.
type levelGraph struct {
	levelCounter
	height  int // The height of a graph.
	scale   int // The height of the scale below a graph.
	colors  int // The index in histogramColors.
	opacity uint8
	heights []int // The distance from the top to the graph for each value.
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (h *levelGraph) ConfigureOutput(out *avfilter.Link) error {
	h.heights = make([]int, h.size())
	h.configure(out, h.size(), h.height+h.scale)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (h *levelGraph) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	link := h.context.Outputs[0]
	return pixels.Draw(h.context, frame, func(out *avutil.Frame) {
		out.SampleAspect = link.SampleAspect
		isRGB := in.PixelFormat.Descriptor().Flags&avutil.PixelRGB != 0
		tones := histogramColors[h.colors]
		if h.display == displayOverlay {
			tones = histogramColors[0]
		}
		background := tones.background.color(0, isRGB)
		background[3] = h.levelCounter.opacity
		h.clear(out, background)
		h.each(frame, h.size(), h.height+h.scale, func(plane, x, y int, largest int32) {
			for i, count := range h.counts {
				if h.logarithmic {
					h.heights[i] = int(math.RoundToEven(float64(h.height) * (1 - h.share(count, largest))))
				} else {
					h.heights[i] = h.height - int((int64(count)*int64(h.height)+int64(largest)-1)/int64(largest))
				}
			}
			graph, background := tones.graph.color(plane, isRGB), tones.background.color(plane, isRGB)
			graph[3], background[3] = h.opacity, h.levelCounter.opacity
			for p := range out.PixelFormat.Descriptor().Planes() {
				if h.unit > 1 {
					drawGraph[uint16](h, out, p, plane, x, y, graph[p], background[p], isRGB)
				} else {
					drawGraph[uint8](h, out, p, plane, x, y, graph[p], background[p], isRGB)
				}
			}
		})
	})
}

// drawGraph draws one plane of a graph and of its scale.
//
// Parameters:
//   - h: the filter.
//   - out: the picture.
//   - p: the plane to draw.
//   - plane: the plane of the component that the graph shows.
//   - left, top: the position.
//   - graph, background: the colors with 8 bits.
//   - isRGB: refer to [graphTone.color].
func drawGraph[T uint8 | uint16](h *levelGraph, out *avutil.Frame, p, plane, left, top int, graph, background uint8, isRGB bool) {
	overlay := h.display == displayOverlay
	row := func(y int) []T { return pixels.PlaneRow[T](out, p, top+y, out.Width)[left:][:len(h.heights)] }
	if overlay {
		graph = 255
	}
	front, back := T(int(graph)*h.unit), T(int(background)*h.unit)
	for y := range h.height {
		if overlay && p != plane {
			break
		}
		dst := row(y)
		for x, start := range h.heights {
			if y >= start {
				dst[x] = front
			} else if !overlay {
				dst[x] = back
			}
		}
	}
	middle := T(127 * h.unit)
	if isRGB {
		middle = 0
	}
	for y := range h.scale {
		dst := row(h.height + y)
		for x := range dst {
			if dst[x] = middle; p == plane {
				dst[x] = T(x)
			}
		}
	}
}

// slideMode tells how the filter thistogram uses the space in the picture.
type slideMode int

const (
	slideFrame   slideMode = iota // A new picture starts when the picture is full.
	slideReplace                  // New columns replace old columns.
	slideScroll                   // The picture moves to the left.
	slideReverse                  // The picture moves to the right.
	slidePicture                  // The output has only full pictures.
)

// temporalHistogram shows each frame as a column. The vertical position is the value.
type temporalHistogram struct {
	levelCounter
	width    int
	envelope bool
	color    [4]uint8 // The color of the envelope: red, green, blue and alpha.
	slide    slideMode

	picture *avutil.Frame // The current picture, or nil.
	column  int           // The position of the next column.
}

// Close implements [avfilter.Closer].
func (t *temporalHistogram) Close() {
	if t.picture != nil {
		t.picture.Release()
		t.picture = nil
	}
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (t *temporalHistogram) ConfigureOutput(out *avfilter.Link) error {
	in := t.context.Inputs[0]
	if t.width == 0 {
		t.width = in.Width
	}
	t.configure(out, t.width, t.size())
	if in.PixelFormat.Descriptor().Flags&avutil.PixelRGB == 0 {
		r, g, b := int(t.color[0]), int(t.color[1]), int(t.color[2])
		// The factors are for BT.709. They have a fraction of 10 bits.
		t.color[0] = uint8((187*r + 629*g + 63*b + 512 + 16<<10) >> 10)
		t.color[1] = uint8((-103*r-347*g+450*b+511)>>10 + 128)
		t.color[2] = uint8((450*r-409*g-41*b+511)>>10 + 128)
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (t *temporalHistogram) FilterFrame(in *avfilter.Link, frame *avutil.Frame) (err error) {
	defer frame.Release()
	link := t.context.Outputs[0]
	isRGB := in.PixelFormat.Descriptor().Flags&avutil.PixelRGB != 0
	if t.picture == nil {
		if t.picture, err = link.NewVideoFrame(); err != nil {
			return err
		}
		background := toneBlack.color(0, isRGB)
		background[3] = t.opacity
		t.clear(t.picture, background)
	} else if err = t.picture.MakeWritable(); err != nil {
		return err
	}
	t.each(frame, t.width, t.size(), func(plane, x, y int, largest int32) {
		if t.unit > 1 {
			drawColumn[uint16](t, plane, x, y, largest, isRGB)
		} else {
			drawColumn[uint8](t, plane, x, y, largest, isRGB)
		}
	})
	t.picture.CopyProperties(frame)
	t.picture.SampleAspect = link.SampleAspect
	if t.column++; t.column >= t.width {
		t.column = 0
		if t.slide == slidePicture || t.slide == slideFrame {
			full := t.picture
			t.picture = nil
			return link.Push(full)
		}
	} else if t.slide == slidePicture {
		return nil
	}
	return link.Push(t.picture.Share())
}

// drawColumn draws the numbers of pixels of one component as a column.
//
// Parameters:
//   - t: the filter.
//   - plane: the plane of the component.
//   - left, top: the position of the graph.
//   - largest: the largest number of pixels.
//   - isRGB: the output is RGB.
func drawColumn[T uint8 | uint16](t *temporalHistogram, plane, left, top int, largest int32, isRGB bool) {
	picture := t.picture
	if t.slide == slideScroll || t.slide == slideReverse {
		t.column = t.width - 1
		if t.slide == slideReverse {
			t.column = 0
		}
		for y := range picture.Height {
			row := pixels.PlaneRow[T](picture, plane, y, picture.Width)
			if t.slide == slideScroll {
				copy(row, row[1:])
			} else {
				copy(row[1:], row)
			}
		}
	}
	x := left + t.column
	start, last := 0, len(t.counts)-1
	if !isRGB && (plane == 1 || plane == 2) {
		start = len(t.counts) / 2
	}
	limit := last - start
	for v, count := range t.counts {
		level := float64(float32(uint32(limit)*uint32(count)) / float32(largest))
		if t.logarithmic {
			level = float64(limit) * t.share(count, largest)
		}
		pixels.PlaneRow[T](picture, plane, top+last-v, picture.Width)[x] = T(start + int(math.RoundToEven(level)))
	}
	if !t.envelope {
		return
	}
	used := func(count int32) bool { return count > 0 }
	low := slices.IndexFunc(t.counts, used)
	high := last
	for !used(t.counts[high]) {
		high--
	}
	for p, color := range t.color[:min(picture.PixelFormat.Descriptor().Planes(), 3)] {
		for _, v := range [2]int{low, high} {
			pixels.PlaneRow[T](picture, p, top+last-v, picture.Width)[x] = T(int(color) * t.unit)
		}
	}
}
