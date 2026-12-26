// Graph of the brightness in each column or row
// Copyright (c) 2012-2016 Paul B Mahol
// Copyright (c) 2013 Marton Balint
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

// Ported to Go from libavfilter/vf_waveform.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"slices"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "waveform", Description: "Video waveform monitor.",
		Commands: avfilter.Only("bgopacity", "envelope", "flags", "intensity", "opacity", "tint0", "tint1"),
		Options: []string{"mode", "intensity", "mirror", "display", "components", "envelope", "filter", "graticule", "opacity", "flags", "scale", "bgopacity",
			"tint0", "tint1", "fitmode", "input"},
		Aliases: map[string]string{
			"m": "mode", "i": "intensity", "r": "mirror", "d": "display", "c": "components", "e": "envelope", "f": "filter", "g": "graticule", "o": "opacity",
			"fl": "flags", "s": "scale", "b": "bgopacity", "t0": "tint0", "t1": "tint1", "fm": "fitmode",
		},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			number := func(name string, value, low float64) float32 { return float32(o.Float(name, value, low, 1)) }
			w := &waveform{
				column: o.NamedInt("mode", 1, 0, 1, map[string]int{"row": 0, "column": 1}) == 1, intensity: number("intensity", 0.04, 0),
				mirror: o.Bool("mirror", true), components: o.Int("components", 1, 1, 15),
				display: avutil.Choice(o, "display", displayStack, map[string]displayMode{
					"overlay": displayOverlay, "stack": displayStack, "parade": displayParade, "0": displayOverlay, "1": displayStack, "2": displayParade,
				}),
				envelope: o.NamedInt("envelope", 0, 0, 3, scopeEnvelopes),
				filter: avutil.Choice(o, "filter", waveLowpass, map[string]waveFilter{
					"lowpass": waveLowpass, "flat": waveFlat, "aflat": waveAFlat, "chroma": waveChroma, "color": waveColor, "acolor": waveAColor,
					"xflat": waveXFlat, "yflat": waveYFlat, "0": waveLowpass, "1": waveFlat, "2": waveAFlat, "3": waveChroma, "4": waveColor,
					"5": waveAColor, "6": waveXFlat, "7": waveYFlat,
				}),
				graticule: o.NamedInt("graticule", 0, 0, 3, map[string]int{"none": 0, "green": waveGreen, "orange": waveOrange, "invert": waveInvert}),
				opacity:   number("opacity", 0.75, 0),
				flags:     avutil.Flags(o, "flags", waveNumbers, map[string]waveFlags{"numbers": waveNumbers, "dots": waveDots}),
				scale: avutil.Choice(o, "scale", scaleDigital, map[string]waveScale{
					"digital": scaleDigital, "millivolts": scaleMillivolts, "ire": scaleIRE, "0": scaleDigital, "1": scaleMillivolts, "2": scaleIRE,
				}),
				background: number("bgopacity", 0.75, 0), tint: [2]float32{number("tint0", 0, -1), number("tint1", 0, -1)},
				fit:   o.NamedInt("fitmode", 0, 0, 1, map[string]int{"none": 0, "size": 1}) == 1,
				first: o.NamedInt("input", 1, 0, 1, map[string]int{"all": 0, "first": 1}) == 1,
			}
			w.scopeFormats = scopeFormats{c, waveInputs}
			switch w.filter {
			case waveLowpass:
				w.inputs = "gbrp gbrap gbrp9 gbrp10 gbrp12 " + waveInputs + " yuv410p gray gray9 gray10 gray12"
			case waveColor, waveAColor:
				w.inputs = "gbrp gbrap gbrp9 gbrp10 gbrp12 " + waveInputs
			}
			return w, nil
		},
	})
}

// waveInputs are the input formats that all types of the graph support.
const waveInputs = "yuv422p yuv420p yuv444p yuv440p yuv411p yuvj440p yuvj411p yuvj420p yuvj422p yuvj444p yuva444p yuva422p yuva420p " +
	"yuv444p9 yuv422p9 yuv420p9 yuva444p9 yuva422p9 yuva420p9 yuv444p10 yuv422p10 yuv420p10 yuva444p10 yuva422p10 yuva420p10 " +
	"yuv444p12 yuv422p12 yuv420p12 yuv440p12 yuva444p12 yuva422p12"

// waveOutputs are the output formats for YUV and for RGB with each depth.
var waveOutputs = [2]map[int]string{
	{8: "yuv444p yuvj444p yuva444p", 9: "yuv444p9 yuva444p9", 10: "yuv444p10 yuva444p10", 12: "yuv444p12 yuva444p12"},
	{8: "gbrp gbrap", 9: "gbrp9", 10: "gbrp10 gbrap10", 12: "gbrp12 gbrap12"},
}

// waveFilter is the type of the graph.
type waveFilter int

const (
	waveLowpass waveFilter = iota // The graph shows one component.
	waveFlat                      // It shows luma, and the limits of chroma above and below luma.
	waveAFlat                     // It shows luma, and the sum of luma and each chroma component.
	waveChroma                    // It shows the distance from gray.
	waveColor                     // Each point of the graph of luma has the color of the last pixel.
	waveAColor                    // This is the same as waveColor, but the brightness is the number of pixels.
	waveXFlat                     // This is the same as waveAFlat, but Cr makes the graph darker.
	waveYFlat                     // This is the same as waveAFlat, but Cb and Cr make the graph darker.
)

// waveFlags are optional parts of the graticule.
type waveFlags int

const (
	waveNumbers waveFlags = 1 << iota
	waveDots              // Draw dots in place of lines.
)

// These are the types of a graticule that is not "none".
const (
	waveGreen = iota + 1
	waveOrange
	waveInvert
)

// waveScale is the unit of the numbers in the graticule.
type waveScale int

const (
	scaleDigital waveScale = iota
	scaleMillivolts
	scaleIRE
)

// waveform shows how many pixels in each column or row have each value.
type waveform struct {
	scopeFormats
	column, mirror, fit, first     bool
	waited                         bool // The filter waited one time for the formats of the input.
	display                        displayMode
	filter                         waveFilter
	flags                          waveFlags
	scale                          waveScale
	components                     int // The components to show. Each component has one bit.
	envelope, graticule            int
	intensity, opacity, background float32
	tint                           [2]float32

	limit  int                // The number of different values.
	size   int                // The length of the axis for the values. It can be larger than limit.
	graphs int                // The number of selected components.
	isRGB  bool               // The program does not know the RGB formats with alpha and more than 8 bits here.
	lines  [4][]waveLine      // The lines of the graticule for each component.
	peaks  [4][4][]waveLimits // The limits of the graphs until now, for each component and each plane.
}

// waveLimits contains two positions on the axis for the values.
type waveLimits struct{ low, high int }

// Negotiate implements [avfilter.Negotiator]. The filter waits until all formats of the input have the same depth and the
// same color model. If they do not get them, the first format selects the depth and the color model.
func (w *waveform) Negotiate() error {
	if !w.limitInputs() {
		return avfilter.ErrAgain
	}
	formats := w.context.Inputs[0].From.PixelFormats
	outputs := waveOutputsFor(formats.Values()[0])
	same := func(f avutil.PixelFormat) bool { return waveOutputsFor(f) == outputs }
	if w.waited && w.first {
		formats.Limit(same)
	} else if w.waited = true; outputs == "" || slices.ContainsFunc(formats.Values(), func(f avutil.PixelFormat) bool { return !same(f) }) {
		return avfilter.ErrAgain
	}
	w.context.Outputs[0].From.PixelFormats = avfilter.NewList(avfilter.PixelFormatsByName(outputs)...)
	return nil
}

// waveOutputsFor returns the names of the output formats, or "" if the filter does not support the input format.
//
// Parameters:
//   - f: the input format.
func waveOutputsFor(f avutil.PixelFormat) string {
	d := f.Descriptor()
	depth := d.Component[0].Depth
	switch {
	case d.Components >= 3:
		return waveOutputs[bit(d.Flags&avutil.PixelRGB != 0)][depth]
	case d.Components == 2:
		return ""
	case depth == 8:
		return "gray"
	}
	return "gray" + strconv.Itoa(depth)
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (w *waveform) ConfigureOutput(out *avfilter.Link) error {
	in := w.context.Inputs[0]
	d := in.PixelFormat.Descriptor()
	w.isRGB, w.limit = d.Flags&avutil.PixelRGB != 0, 1<<d.Component[0].Depth
	switch w.size = w.limit; w.filter {
	case waveFlat:
		w.size *= 3
	case waveAFlat, waveXFlat, waveYFlat:
		w.size *= 2
	}
	w.graphs = 0
	for i := range d.Components {
		w.graphs += w.components >> i & 1
	}
	if w.graphs == 0 {
		return errors.New("waveform: the option components selects no component of the picture")
	}
	length := in.Height // The length of the axis for the position in the picture.
	if w.column {
		length = in.Width
	}
	for i := range w.peaks {
		start, _ := w.offsets(w.number(i), length)
		for p := range w.peaks[i] {
			w.peaks[i][p] = make([]waveLimits, length)
			for x := range w.peaks[i][p] {
				w.peaks[i][p][x] = waveLimits{start + w.size - 1, start}
			}
		}
		if w.isRGB {
			w.lines[i] = w.newLines(0)
		} else {
			w.lines[i] = w.newLines(i)
		}
	}
	values, positions := w.size, length
	switch w.display {
	case displayStack:
		values *= w.graphs
	case displayParade:
		positions *= w.graphs
	}
	aspect := avutil.Rational{Num: 1, Den: 1}
	if out.Width, out.Height = values, positions; w.column {
		out.Width, out.Height = positions, values
	}
	if w.fit && w.column {
		aspect = avutil.Rational{Num: w.size * w.graphs, Den: in.Height}
	} else if w.fit {
		aspect = avutil.Rational{Num: in.Width, Den: w.size * w.graphs}
	}
	out.SampleAspect, _ = avutil.Reduce(int64(aspect.Num), int64(aspect.Den), 1<<31-1)
	return nil
}

// number returns the number of the graph for a component.
//
// Parameters:
//   - component: the component.
func (w *waveform) number(component int) int {
	graph := 0
	for i := range component {
		graph += w.components >> i & 1
	}
	return graph
}

// offsets returns the position of a graph, on the axis for the values and on the axis for the position in the picture.
//
// Parameters:
//   - graph: the number of the graph.
//   - length: the length of the axis for the position in the picture.
func (w *waveform) offsets(graph, length int) (value, position int) {
	switch w.display {
	case displayStack:
		value = graph * w.size
	case displayParade:
		position = graph * length
	}
	return value, position
}

// Succeed implements [avfilter.Successor].
func (w *waveform) Succeed(previous avfilter.Filter) {
	w.peaks = previous.(*waveform).peaks
}

// FilterFrame implements [avfilter.FrameFilter].
func (w *waveform) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Draw(w.context, frame, func(out *avutil.Frame) {
		out.SampleAspect, out.Color.Range = w.context.Outputs[0].SampleAspect, avutil.RangeFull
		if w.limit > 256 {
			drawWaveform[uint16](w, frame, out)
		} else {
			drawWaveform[uint8](w, frame, out)
		}
	})
}

// waveGraph draws the graph of one component.
type waveGraph[T uint8 | uint16] struct {
	*waveform
	in            *avutil.Frame
	out           *canvas[T]
	background    [4]T
	component     int
	value, length int // The offset on the axis for the values, and the length of the other axis.
	position      int // The offset on the axis for the position in the picture.
	intensity     int

	// The index of a point is start + x*stepX + y*stepY + value*step.
	start, stepX, stepY, step int
}

// drawWaveform draws the graphs for one picture.
//
// Parameters:
//   - w: the filter.
//   - in, out: the picture and the graphs.
func drawWaveform[T uint8 | uint16](w *waveform, in, out *avutil.Frame) {
	c := newCanvas[T](out, false)
	unit := T(w.limit / 256)
	g := waveGraph[T]{waveform: w, in: in, out: c, intensity: int(w.intensity * float32(w.limit-1)), length: in.Height}
	if w.column {
		g.length = in.Width
	}
	if g.background[3] = T(uint8(int(w.background*float32(w.limit-1)))) * unit; !w.isRGB {
		g.background[1], g.background[2] = 127*unit, 127*unit
	}
	c.clear(g.background)
	for i := range in.PixelFormat.Descriptor().Components {
		if w.components>>i&1 != 0 {
			g.component = i
			g.draw()
		}
	}
	if w.graticule != 0 {
		drawWaveLines(&g)
	}
}

// draw adds the graph of the component.
func (g *waveGraph[T]) draw() {
	g.value, g.position = g.offsets(g.number(g.component), g.length)
	c, first := g.out, g.value
	if g.mirror {
		first += g.size - 1
	}
	if g.column {
		g.start, g.stepX, g.stepY, g.step = c.index(g.position, first), 1, 0, c.stride
	} else {
		g.start, g.stepX, g.stepY, g.step = c.index(first, g.position), 0, c.stride, 1
	}
	if g.mirror {
		g.step = -g.step
	}
	d := g.in.PixelFormat.Descriptor()
	own := d.Component[g.component].Plane
	planes := []int{own, (own + 1) % d.Components, (own + 2) % d.Components}
	switch g.filter {
	case waveLowpass:
		planes = planes[:1]
		if !g.isRGB && g.display != displayOverlay {
			planes[0] = 0
		}
		g.drawComponent(planes[0])
	case waveChroma:
		g.drawChroma(planes)
		planes = planes[:1]
	case waveColor, waveAColor:
		g.drawColor(planes)
		planes = planes[:1]
	case waveFlat:
		g.drawFlat(planes)
		planes = planes[:2]
	default:
		g.drawSums(planes)
	}
	for _, p := range planes {
		g.drawEnvelope(p)
	}
}

// add makes a point brighter.
//
// Parameters:
//   - pixel: the point.
func (g *waveGraph[T]) add(pixel *T) {
	*pixel = T(min(int(*pixel)+g.intensity, g.limit-1))
}

// subtract makes a point darker.
//
// Parameters:
//   - pixel: the point.
func (g *waveGraph[T]) subtract(pixel *T) {
	*pixel = T(max(int(*pixel)-g.intensity, 0))
}

// drawComponent draws the values of the component.
//
// Parameters:
//   - plane: the plane of the output.
func (g *waveGraph[T]) drawComponent(plane int) {
	d := g.in.PixelFormat.Descriptor()
	source := d.Component[g.component].Plane
	width, height := pixels.PlaneSize(g.in, source)
	// A value with a lower resolution fills more than one position.
	stepX, stepY, copies := g.stepX, g.stepY, 1
	if chroma := g.component == 1 || g.component == 2; chroma && !g.isRGB {
		if g.column {
			copies = 1 << d.ChromaShiftX
		} else {
			copies = 1 << d.ChromaShiftY
		}
	}
	along := stepX + stepY // One of them is zero.
	stepX, stepY = stepX*copies, stepY*copies
	dst := g.out.planes[plane]
	for y := range height {
		row := pixels.PlaneRow[T](g.in, source, y, width)
		for i := range copies {
			start := g.start + y*stepY + i*along
			// The last position can be outside of the picture.
			if last := y*copies + i; !g.column && g.position+last >= g.out.height {
				break
			}
			values := row
			if g.column && g.position+(width-1)*copies+i >= g.out.width {
				values = row[:width-1]
			}
			for x, v := range values {
				g.add(&dst[start+x*stepX+min(int(v), g.limit-1)*g.step])
			}
		}
	}
	if g.display == displayOverlay || g.isRGB || len(g.out.planes) < 3 {
		return
	}
	if g.column {
		g.drawTint(width * copies)
	} else {
		g.drawTint(height * copies)
	}
}

// drawTint gives the points of the graph the color from the options.
//
// Parameters:
//   - length: the number of positions that the graph has.
func (g *waveGraph[T]) drawTint(length int) {
	var tint [2]T
	for i, t := range g.tint {
		tint[i] = T(float32(0.5*(t+1)) * float32(g.size-1))
	}
	x, y, width, height := g.value, g.position, g.limit, length
	if g.column {
		x, y, width, height = y, x, height, width
	}
	width, height = min(width, g.out.width-x), min(height, g.out.height-y)
	for row := range height {
		at := g.out.index(x, y+row)
		first, second := g.out.planes[1][at:][:width], g.out.planes[2][at:][:width]
		for i, v := range g.out.planes[0][at:][:width] {
			if v != g.background[0] {
				first[i], second[i] = tint[0], tint[1]
			}
		}
	}
}

// eachPixel gives the values of three components for each pixel of the input.
//
// Parameters:
//   - planes: the planes of the components.
//   - draw: gets the index of the point for the value zero, and the values.
func (g *waveGraph[T]) eachPixel(planes []int, draw func(at, first, second, third int)) {
	d := g.in.PixelFormat.Descriptor()
	var rows [3][]T
	var shiftX, shiftY [3]int
	for i, p := range planes {
		if (p == 1 || p == 2) && !g.isRGB {
			shiftX[i], shiftY[i] = d.ChromaShiftX, d.ChromaShiftY
		}
	}
	for y := range g.in.Height {
		for i, p := range planes {
			rows[i] = pixels.PlaneRow[T](g.in, p, y>>shiftY[i], (g.in.Width-1)>>shiftX[i]+1)
		}
		at, first, second, third := g.start+y*g.stepY, rows[0], rows[1], rows[2]
		for x := range g.in.Width {
			draw(at, int(first[x>>shiftX[0]]), int(second[x>>shiftX[1]]), int(third[x>>shiftX[2]]))
			at += g.stepX
		}
	}
}

// drawFlat draws the component and the distance of the other two components from gray.
//
// Parameters:
//   - planes: the planes of the component and of the next two components.
func (g *waveGraph[T]) drawFlat(planes []int) {
	first, second := g.out.planes[planes[0]], g.out.planes[planes[1]]
	last, middle := g.limit-1, g.limit/2
	g.eachPixel(planes, func(at, a, b, c int) {
		value, around := min(a, last)+g.limit, distance(b, middle)+distance(c, middle)
		if g.limit > 256 {
			around = min(around, last)
		}
		g.add(&first[at+value*g.step])
		g.add(&second[at+(value-around)*g.step])
		g.add(&second[at+(value+around)*g.step])
	})
}

// drawSums draws the component and the sum of the component and each of the other two components.
//
// Parameters:
//   - planes: refer to [waveGraph.drawFlat].
func (g *waveGraph[T]) drawSums(planes []int) {
	luma, blue, red := g.out.planes[planes[0]], g.out.planes[planes[1]], g.out.planes[planes[2]]
	changeBlue, changeRed := g.add, g.add
	if g.filter == waveYFlat {
		changeBlue = g.subtract
	}
	if g.filter != waveAFlat {
		changeRed = g.subtract
	}
	last, middle := g.limit-1, g.limit/2
	g.eachPixel(planes, func(at, a, b, c int) {
		value := min(a, last)
		g.add(&luma[at+(value+middle)*g.step])
		changeBlue(&blue[at+(value+min(b, last))*g.step])
		changeRed(&red[at+(value+min(c, last))*g.step])
	})
}

// drawChroma draws the distance of the next two components from gray.
//
// Parameters:
//   - planes: refer to [waveGraph.drawFlat].
func (g *waveGraph[T]) drawChroma(planes []int) {
	dst := g.out.planes[planes[0]]
	last, middle := g.limit-1, g.limit/2
	second := middle + 1 // FFmpeg uses different values for the second component.
	if g.limit == 256 {
		second = middle - 1
	}
	g.eachPixel([]int{planes[1], planes[2], planes[2]}, func(at, a, b, _ int) {
		sum := distance(a, middle) + distance(b, second)
		if g.limit > 256 {
			sum = min(sum, last)
		} else if sum > last && !g.fits(sum) {
			return
		}
		g.add(&dst[at+sum*g.step])
	})
}

// fits tells if a value outside of the graph is in the picture. Then it is in the graph of a different component.
//
// Parameters:
//   - value: the value.
func (g *waveGraph[T]) fits(value int) bool {
	at, all := g.value+value, g.out.width
	if g.mirror {
		at = g.value + g.size - 1 - value
	}
	if g.column {
		all = g.out.height
	}
	return at >= 0 && at < all
}

// drawColor draws the component with the colors of the picture.
//
// Parameters:
//   - planes: refer to [waveGraph.drawFlat].
func (g *waveGraph[T]) drawColor(planes []int) {
	first, second, third := g.out.planes[planes[0]], g.out.planes[planes[1]], g.out.planes[planes[2]]
	count := g.filter == waveAColor
	g.eachPixel(planes, func(at, a, b, c int) {
		value := min(a, g.limit-1)
		at += value * g.step
		if count {
			g.add(&first[at])
		} else {
			first[at] = T(value)
		}
		second[at], third[at] = T(b), T(c)
	})
}

// drawEnvelope marks the lowest and the highest point of the graph for each position.
//
// Parameters:
//   - plane: the plane of the output.
func (g *waveGraph[T]) drawEnvelope(plane int) {
	if g.envelope == 0 {
		return
	}
	dst, background, last := g.out.planes[plane], g.background[plane], T(g.limit-1)
	start, step, along := g.out.index(0, g.position), 1, g.out.stride
	if g.column {
		start, step, along = g.out.index(g.position, 0), g.out.stride, 1
	}
	length := g.length
	peaks := g.peaks[g.component][plane]
	for i := range length {
		at := start + i*along
		// find returns the first point that is not background, or the end.
		find := func(from, to, direction int) int {
			for from != to && dst[at+from*step] == background {
				from += direction
			}
			return from
		}
		// As in FFmpeg, the last value is not a part of the search.
		low, high := g.value, g.value+g.size-1
		if g.envelope&envelopePeak != 0 {
			// Look only for points that are outside of the old limits.
			peak := &peaks[i]
			peak.low = find(low, min(high, peak.low), 1)
			peak.high = max(peak.high, find(high-1, peak.high-1, -1))
		}
		if g.envelope&envelopeInstant != 0 {
			if first := find(low, high, 1); first < high {
				dst[at+first*step] = last
				dst[at+find(high-1, low-1, -1)*step] = last
			}
		}
		if g.envelope&envelopePeak != 0 {
			dst[at+peaks[i].low*step], dst[at+peaks[i].high*step] = last, last
		}
	}
}

// waveLine is one line of the graticule.
type waveLine struct {
	name     string
	position int // The position on the axis for the values.
}

// newLines returns the lines of the graticule for a component.
//
// Parameters:
//   - component: the component.
func (w *waveform) newLines(component int) (lines []waveLine) {
	unit, base := w.limit/256, 0
	switch w.filter {
	case waveFlat:
		base = w.limit
	case waveAFlat, waveXFlat, waveYFlat:
		base = w.limit / 2
	}
	add := func(name, position int) { lines = append(lines, waveLine{strconv.Itoa(name), position + base}) }
	if w.scale == scaleDigital && w.filter == waveChroma {
		for i := 50; i <= 250; i += 50 {
			position := i * unit
			if position == 250 {
				position = 255
			}
			add(position, position)
		}
		return lines
	}
	// These are the limits of the component with 8 bits.
	low, high := 16, 240
	switch component {
	case 0:
		high = 235
	case 3:
		low, high = 0, 256
	}
	if w.scale == scaleDigital {
		for _, v := range [3]int{low, 128, high} {
			position := min(v*unit, w.limit-1)
			add(position, position)
		}
		return lines
	}
	step, first, last := 25, 0, 4
	if w.scale == scaleMillivolts {
		step = 175
	} else if base > 0 {
		first, last = -1, 5
	}
	for i := first; i <= last; i++ {
		// The calculation rounds to the nearest position.
		position := ((4*low+(high-low)*i)*unit + 2) >> 2
		if i < 0 || i > 4 {
			position = (4*low + (high-low)*i + 2) >> 2 * unit
		} else if first == 0 {
			position = min(position, w.limit-1)
		}
		add(i*step, position)
	}
	return lines
}

// drawWaveLines draws the graticule.
//
// Parameters:
//   - g: a graph of the picture.
func drawWaveLines[T uint8 | uint16](g *waveGraph[T]) {
	c, last := g.out, 255*T(g.limit/256)
	k := ink[T]{color: [4]T{last, 0, 0, last}, opacity: g.opacity, invert: g.graticule == waveInvert}
	if k.invert {
		k.color[1] = last
	}
	if g.graticule != waveGreen {
		k.color[2] = last
	}
	step := 1
	if g.flags&waveDots != 0 {
		step = 3
	}
	drawn, components := 0, g.in.PixelFormat.Descriptor().Components
	for i := range components {
		if g.components>>i&1 == 0 || g.display == displayOverlay && drawn > 0 {
			continue
		}
		value, position := g.offsets(drawn, g.length)
		drawn++
		length := g.length
		for _, line := range g.lines[i] {
			at := value + line.position
			if g.mirror {
				at = value + g.size - 1 - line.position
			}
			for p, plane := range c.planes[:min(len(c.planes), components)] {
				for j := 0; j < length; j += step {
					if g.column {
						k.dot(&plane[c.index(position+j, at)], p)
					} else {
						k.dot(&plane[c.index(at, position+j)], p)
					}
				}
			}
		}
		if g.flags&waveNumbers == 0 {
			continue
		}
		for _, line := range g.lines[i] {
			at := value + line.position
			if g.mirror {
				at = value + g.size - 1 - line.position
			}
			if at -= 10; at < 0 {
				at = 4
			}
			if g.column {
				c.text(&k, position+2, at, line.name, false)
			} else {
				c.text(&k, at, position+2, line.name, true)
			}
		}
	}
}
