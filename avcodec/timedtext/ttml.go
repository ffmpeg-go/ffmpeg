// TTML decoder
// Copyright (C) 2015-2017 VLC authors and VideoLAN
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

// Ported to Go from modules/codec/ttml/substtml.c in VLC 4.0 (development version).

package timedtext

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/ttml"
	"github.com/avsuite-go/ffmpeg/internal/xmltree"
)

func init() {
	register("ttml", "Timed Text Markup Language", func(*avcodec.Parameters, *ass.Header) (reader, error) { return markupReader{}, nil })
}

// markupReader reads TTML. Each packet is a complete document.
type markupReader struct{}

// read implements [reader]. The times in a document are those of the file, but a program can change the time of a packet.
// If a document has only one part, the function thus uses the start of the packet. An MP4 file has no space between the
// packets, thus a packet can be longer than its document.
func (markupReader) read(p *avcodec.Packet) ([]screen, error) {
	d, err := ttml.Parse(p.Data)
	if d == nil {
		return nil, err
	}
	points := d.Points()
	if len(points) < 2 {
		return nil, nil
	}
	r := newMarkupRenderer(d)
	if len(points) == 2 {
		s := screen{texts: r.render(points[0])}
		if length := points[1] - points[0]; points[1] != ttml.Forever && (p.Duration <= 0 || length < duration(p.Duration, p.TimeBase)) {
			s.duration = length.Milliseconds()
		}
		return []screen{s}, nil
	}

	first, last := time.Duration(0), ttml.Forever
	if p.PTS != avutil.NoTimestamp && p.TimeBase.Num != 0 {
		first = duration(p.PTS, p.TimeBase)
		if p.Duration > 0 {
			last = first + duration(p.Duration, p.TimeBase)
		}
		if first >= points[len(points)-1] || last <= points[0] {
			if last != ttml.Forever {
				last -= first - points[0]
			}
			first = points[0]
		}
	}
	var screens []screen
	for i, end := range points[1:] {
		start := max(points[i], first)
		if end = min(end, last); start >= end {
			continue
		}
		s := screen{offset: (start - first).Milliseconds(), texts: r.render(points[i])}
		if end != ttml.Forever {
			s.duration = (end - start).Milliseconds()
		}
		screens = append(screens, s)
	}
	return screens, nil
}

// duration converts a number of units of a time base.
//
// Parameters:
//   - units: the number.
//   - base: the time base.
func duration(units int64, base avutil.Rational) time.Duration {
	return time.Duration(avutil.RescaleTime(units, base, avutil.Microseconds)) * time.Microsecond
}

// markupRenderer makes texts from a document.
type markupRenderer struct {
	document        *ttml.Document
	styles, regions map[string]*xmltree.Node
	columns, rows   float64 // The number of cells on the screen. A cell is a unit of length.
	width, height   float64 // The size of the screen in pixels, or zero.
}

// newMarkupRenderer reads the parameters, the styles and the regions of a document.
//
// Parameters:
//   - d: the document.
func newMarkupRenderer(d *ttml.Document) *markupRenderer {
	r := &markupRenderer{
		document: d, styles: map[string]*xmltree.Node{}, regions: map[string]*xmltree.Node{}, columns: 32, rows: 15,
	}
	var visit func(n *xmltree.Node)
	visit = func(n *xmltree.Node) {
		for _, child := range n.Children {
			id := ttml.Attribute(child, ttml.SpaceXML, "id")
			if id == "" {
				id = child.Attribute("", "id")
			}
			switch child.Name {
			case "style":
				r.styles[id] = child
			case "region":
				r.regions[id] = child
			}
			if child.Name != "body" {
				visit(child)
			}
		}
	}
	visit(d.Root)
	if cells := strings.Fields(ttml.Attribute(d.Root, ttml.SpaceParameter, "cellResolution")); len(cells) == 2 {
		columns, err := strconv.Atoi(cells[0])
		rows, err2 := strconv.Atoi(cells[1])
		if err == nil && err2 == nil && columns > 0 && rows > 0 {
			r.columns, r.rows = float64(columns), float64(rows)
		}
	}
	if size := strings.Fields(ttml.Attribute(d.Root, ttml.SpaceStyling, "extent")); len(size) == 2 {
		width, unit := readLength(size[0])
		height, unit2 := readLength(size[1])
		if unit == "px" && unit2 == "px" && width > 0 && height > 0 {
			r.width, r.height = width, height
		}
	}
	return r
}

// markupStyle contains the styles that have an effect on a text.
type markupStyle struct {
	layout
	look     ass.Look
	fontSize float64 // The size of the font in ASS, before the conversion to an integer.

	keepSpaces, hidden bool

	hasExtent                       bool
	isRightToLeft, embeds, override bool
}

// region is the text of one region of the screen.
type region struct {
	name string
	*flow
	layout layout
}

// render returns the text of each region at a time.
//
// Parameters:
//   - at: the time.
func (r *markupRenderer) render(at time.Duration) (texts []string) {
	body := r.document.Snapshot(at)
	if body == nil {
		return nil
	}
	s := &markupScreen{markupRenderer: r}
	s.visit(body, []*xmltree.Node{r.document.Root}, "")
	for _, area := range s.regions {
		if text := area.String(); text != "" {
			texts = append(texts, area.layout.markup()+text)
		}
	}
	return texts
}

// markupScreen makes the texts for one time.
type markupScreen struct {
	*markupRenderer
	regions []*region
}

// visit adds the text of an element that is not in a paragraph.
//
// Parameters:
//   - n: the element.
//   - parents: the elements that contain it, from the root.
//   - name: the name of the region.
func (s *markupScreen) visit(n *xmltree.Node, parents []*xmltree.Node, name string) {
	path := append(slices.Clip(parents), n)
	if own := n.Attribute("", "region"); own != "" {
		name = own
	}
	if n.Name == "p" {
		style := s.regionStyle(name)
		parent := style
		for _, n := range path {
			style, parent = s.style(n, style), style
		}
		s.paragraph(n, style, parent, name)
		return
	}
	for _, child := range n.Children {
		if child.Name != "" {
			s.visit(child, path, name)
		}
	}
}

// paragraph adds the text of a paragraph, or of an element in a paragraph.
//
// Parameters:
//   - n: the element.
//   - style: its style.
//   - parent: the style of the element that contains it.
//   - name: the name of the region.
func (s *markupScreen) paragraph(n *xmltree.Node, style, parent markupStyle, name string) {
	i := slices.IndexFunc(s.regions, func(r *region) bool { return r.name == name })
	if i < 0 {
		i = len(s.regions)
		s.regions = append(s.regions, &region{name: name, flow: newFlow(), layout: style.layout})
	}
	area := s.regions[i]
	if n.Name == "p" {
		area.newLine()
	}
	for _, child := range n.Children {
		if child.Name == "set" { // A change of the style for a part of the time.
			style.apply(s.markupRenderer, child, parent)
		}
	}
	for _, child := range n.Children {
		switch child.Name {
		case "":
			if !style.hidden {
				before, after := style.marks()
				area.add(before+child.Text+after, style.look, style.keepSpaces)
			}
		case "br":
			area.newLine()
		case "set":
		default:
			s.paragraph(child, s.style(child, style), style, name)
		}
	}
}

// marks returns the characters of Unicode that select the direction of a text.
func (s *markupStyle) marks() (before, after string) {
	switch {
	case s.override && s.isRightToLeft:
		return "\u202E", "\u202C"
	case s.override:
		return "\u202D", "\u202C"
	case s.embeds && s.isRightToLeft:
		return "\u202B", "\u202C"
	case s.embeds:
		return "\u202A", "\u202C"
	case s.isRightToLeft:
		return "\u2067", "\u2069"
	}
	return "", ""
}

// regionStyle returns the style of a region. All elements in the region inherit it.
//
// Parameters:
//   - name: the name of the region. The text is at the bottom of the screen if there is no region with this name.
func (r *markupRenderer) regionStyle(name string) markupStyle {
	usual := markupStyle{layout: usualLayout, look: ass.NewLook(), fontSize: ass.DefaultFontSize}
	area := r.regions[name]
	if area == nil {
		return usual
	}
	s := usual
	s.layout = layout{horizontal: left, vertical: top, width: 1, height: 1}
	s.applyReferences(r, area, usual, 0)
	for _, child := range area.Children {
		if child.Name == "style" {
			s.apply(r, child, usual)
		}
	}
	s.apply(r, area, usual)
	return s
}

// style returns the style of an element. The attributes of the element have priority, then the styles to which it refers, and
// then the element that contains it.
//
// Parameters:
//   - n: the element.
//   - parent: the style of the element that contains it.
func (r *markupRenderer) style(n *xmltree.Node, parent markupStyle) markupStyle {
	s := parent
	s.embeds, s.override = false, false
	s.applyReferences(r, n, parent, 0)
	s.apply(r, n, parent)
	if n == r.document.Root {
		s.layout = parent.layout // The size of the root is that of the screen.
	}
	return s
}

// applyReferences changes the style to the styles with the names in the attribute of an element.
//
// Parameters:
//   - r: the renderer.
//   - n: the element.
//   - parent: the style of the element that contains it.
//   - depth: the number of styles that refer to this one.
func (s *markupStyle) applyReferences(r *markupRenderer, n *xmltree.Node, parent markupStyle, depth int) {
	const deepest = 4
	for name := range strings.FieldsSeq(n.Attribute("", "style")) {
		if referred := r.styles[name]; referred != nil {
			if depth < deepest {
				s.applyReferences(r, referred, parent, depth+1)
			}
			s.apply(r, referred, parent)
		}
	}
}

// apply changes the style to the attributes of an element.
//
// Parameters:
//   - r: the renderer.
//   - n: the element.
//   - parent: the style to which relative sizes refer.
func (s *markupStyle) apply(r *markupRenderer, n *xmltree.Node, parent markupStyle) {
	for i := range n.Attributes {
		a := &n.Attributes[i]
		switch space := ttml.NormalSpace(a.Name.Space); {
		case space == ttml.SpaceXML && a.Name.Local == "space":
			s.keepSpaces = a.Value == "preserve"
		case space == ttml.SpaceStyling:
			s.set(r, a.Name.Local, strings.TrimSpace(a.Value), parent)
		}
	}
}

// set changes one property.
//
// Parameters:
//   - r: the renderer.
//   - name, value: the name and the value of the property.
//   - parent: the style to which relative sizes refer.
func (s *markupStyle) set(r *markupRenderer, name, value string, parent markupStyle) {
	switch name {
	case "color":
		if c, ok := parseColor(value); ok {
			s.look.Color = c
		}
	case "fontFamily":
		s.look.Font = fontName(value)
	case "fontStyle":
		s.look.Italic = value == "italic" || value == "oblique"
	case "fontWeight":
		s.look.Bold = value == "bold"
	case "textDecoration":
		for word := range strings.FieldsSeq(value) {
			switch word {
			case "none":
				s.look.Underline, s.look.Strikeout = false, false
			case "underline", "noUnderline":
				s.look.Underline = word == "underline"
			case "lineThrough", "noLineThrough":
				s.look.Strikeout = word == "lineThrough"
			}
		}
	case "textOutline":
		s.setOutline(value)
	case "fontSize":
		sizes := strings.Fields(value)
		if len(sizes) == 0 {
			return
		}
		size, unit := readLength(sizes[len(sizes)-1]) // The last one is the height.
		switch height, ok := r.length(size, unit, r.rows, r.height); {
		case size <= 0:
			return
		case unit == "%":
			s.fontSize = parent.fontSize * size / 100
		case unit == "em":
			s.fontSize = parent.fontSize * size
		case ok:
			s.fontSize = fontSize(height)
		}
		s.look.Size = int(math.Round(min(max(s.fontSize, 1), ass.DefaultHeight)))
	case "textAlign":
		switch value {
		case "center":
			s.horizontal = center
		case "right", "end":
			s.horizontal = right
		default:
			s.horizontal = left
		}
	case "displayAlign":
		switch value {
		case "after":
			s.vertical = bottom
		case "center":
			s.vertical = middle
		default:
			s.vertical = top
		}
	case "origin":
		if x, y, ok := r.pair(value); ok {
			if !s.hasExtent {
				s.width, s.height = 1-x, 1-y
			}
			s.x, s.y, s.hasPosition = x, y, true
		}
	case "extent":
		if width, height, ok := r.pair(value); ok {
			s.width, s.height, s.hasPosition, s.hasExtent = width, height, true, true
		}
	case "display":
		s.hidden = value == "none"
	case "visibility":
		if value == "hidden" {
			s.look.Color |= 255 << 24
		}
	case "direction":
		s.isRightToLeft = value == "rtl"
	case "writingMode":
		s.isRightToLeft = value == "rl" || value == "rltb"
	case "unicodeBidi":
		s.embeds, s.override = value == "embed", value == "bidiOverride"
	}
}

// setOutline reads the color and the width of an outline.
//
// Parameters:
//   - value: the text. The color is optional.
func (s *markupStyle) setOutline(value string) {
	words := strings.Fields(value)
	if len(words) == 0 {
		return
	}
	if words[0] == "none" {
		s.look.Border = 0
		return
	}
	if c, ok := parseColor(words[0]); ok {
		s.look.Outline = c
		words = words[1:]
	}
	if len(words) > 0 {
		if width, unit := readLength(words[0]); unit != "" && width == 0 {
			s.look.Border = 0
		} else if s.look.Border == 0 {
			s.look.Border = 1
		}
	}
}

// fontName returns the name of a font for a list of names. It returns the usual font for the names that only specify a type.
//
// Parameters:
//   - list: the list, with commas between the names.
func fontName(list string) string {
	name, _, _ := strings.Cut(list, ",")
	name = strings.Trim(name, ` "'`)
	switch strings.ToLower(name) {
	case "monospace", "monospaceserif", "monospacesansserif":
		return "Monospace"
	case "", "default", "sansserif", "serif", "proportionalsansserif", "proportionalserif":
		return ass.DefaultFont
	}
	if strings.ContainsAny(name, `\{}`) {
		return ass.DefaultFont
	}
	return name
}

// readLength reads a number and its unit.
//
// Parameters:
//   - text: the text, such as "10%", "1.5c" or "20px".
func readLength(text string) (value float64, unit string) {
	number := strings.TrimRight(text, "%abcdefghijklmnopqrstuvwxyz")
	value, err := strconv.ParseFloat(number, 64)
	if err != nil || math.IsNaN(value) || math.Abs(value) > 1e6 {
		return 0, ""
	}
	return value, text[len(number):]
}

// length converts a length to a part of the size of the screen. The result is false if this is not possible.
//
// Parameters:
//   - value, unit: the length.
//   - cells: the size of the screen in cells.
//   - pixels: the size of the screen in pixels, or zero.
func (r *markupRenderer) length(value float64, unit string, cells, pixels float64) (part float64, ok bool) {
	switch unit {
	case "%", "rw", "rh":
		return value / 100, true
	case "c":
		return value / cells, true
	case "px":
		if pixels > 0 {
			return value / pixels, true
		}
	}
	return 0, false
}

// pair reads a width and a height as parts of the size of the screen.
//
// Parameters:
//   - text: the text, such as "10% 80%".
func (r *markupRenderer) pair(text string) (x, y float64, ok bool) {
	words := strings.Fields(text)
	if len(words) != 2 {
		return 0, 0, false
	}
	value, unit := readLength(words[0])
	x, ok = r.length(value, unit, r.columns, r.width)
	value, unit = readLength(words[1])
	y, okY := r.length(value, unit, r.rows, r.height)
	return x, y, ok && okY
}
