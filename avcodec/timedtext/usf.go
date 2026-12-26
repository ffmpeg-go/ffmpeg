// Universal Subtitle Format (USF) decoder
// Copyright (C) 2000-2006 VLC authors and VideoLAN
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

// Ported to Go from modules/codec/subsusf.c in VLC 4.0 (development version).

package timedtext

import (
	"bytes"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/internal/xmltree"
)

func init() {
	register("usf", "Universal Subtitle Format", newUniversalReader)
}

// universalReader reads USF. A packet contains the texts of one subtitle.
type universalReader struct {
	width, height float64 // The size of the image in pixels, or zero.
	styles        map[string]universalStyle
}

// universalStyle is a style of a file.
type universalStyle struct {
	layout
	look       ass.Look
	fontSize   float64
	marginX    string // The distance from the side of the screen, in pixels or percent.
	marginY    string
	hasMargins bool
}

// usualStyle is the name of the style for a text without a style.
const usualStyle = "default"

// newUniversalReader makes the reader. Refer to [register].
func newUniversalReader(stream *avcodec.Parameters, _ *ass.Header) (reader, error) {
	usual := universalStyle{layout: usualLayout, look: ass.NewLook(), fontSize: ass.DefaultFontSize}
	r := &universalReader{styles: map[string]universalStyle{usualStyle: usual}}
	if len(bytes.TrimSpace(stream.Extradata)) == 0 {
		return r, nil
	}
	d, err := xmltree.Parse(stream.Extradata)
	if d == nil {
		return nil, err
	}
	if metadata := d.Root.Find("metadata"); metadata != nil {
		if size := metadata.Find("resolution"); size != nil {
			width, err := strconv.Atoi(strings.TrimSpace(size.Attribute("", "x")))
			height, err2 := strconv.Atoi(strings.TrimSpace(size.Attribute("", "y")))
			if err == nil && err2 == nil && width > 0 && height > 0 {
				r.width, r.height = float64(width), float64(height)
			}
		}
	}
	if styles := d.Root.Find("styles"); styles != nil {
		for _, n := range styles.Children {
			if !strings.EqualFold(n.Name, "style") {
				continue
			}
			s := r.styles[usualStyle] // All styles start with the properties of this one.
			if font := n.Find("fontstyle"); font != nil {
				s.setFont(r, font)
			}
			if position := n.Find("position"); position != nil {
				s.setPosition(position)
			}
			r.styles[strings.ToLower(n.Attribute("", "name"))] = s
		}
	}
	return r, nil
}

// setFont changes the properties to those of an element.
//
// Parameters:
//   - r: the reader.
//   - n: the element.
func (s *universalStyle) setFont(r *universalReader, n *xmltree.Node) {
	alpha := -1.0
	for i := range n.Attributes {
		value := strings.TrimSpace(n.Attributes[i].Value)
		isOn := strings.EqualFold(value, "yes")
		switch strings.ToLower(n.Attributes[i].Name.Local) {
		case "face":
			s.look.Font = fontName(value)
		case "size":
			s.setSize(r, value)
		case "italic":
			s.look.Italic = isOn
		case "weight":
			s.look.Bold = strings.EqualFold(value, "bold")
		case "underline":
			s.look.Underline = isOn
		case "color":
			setUniversalColor(&s.look.Color, value)
		case "outline-color":
			setUniversalColor(&s.look.Outline, value)
		case "outline-level":
			if width, err := strconv.Atoi(value); err == nil && width >= 0 {
				s.look.Border = min(width, 10)
			}
		case "alpha":
			if percent, err := strconv.ParseFloat(value, 64); err == nil && percent >= 0 && percent <= 100 {
				alpha = percent
			}
		}
	}
	if alpha >= 0 {
		s.look.Color = s.look.Color&(1<<24-1) | uint32(alpha*255/100)<<24
	}
}

// setSize changes the size of the font. A sign shows that the size is relative.
//
// Parameters:
//   - r: the reader.
//   - text: the size.
func (s *universalStyle) setSize(r *universalReader, text string) {
	const largestStep = 5 // A step is one tenth of the size.
	size, err := strconv.Atoi(text)
	if err != nil {
		return
	}
	if isRelative := text[0] == '+' || text[0] == '-'; isRelative && size >= -largestStep && size <= largestStep {
		s.fontSize *= 1 + float64(size)/10
	} else {
		s.fontSize = math.Abs(float64(size))
		if r.height > 0 {
			s.fontSize *= ass.DefaultHeight / r.height
		}
	}
	s.look.Size = int(math.Round(min(max(s.fontSize, 1), ass.DefaultHeight)))
}

// setUniversalColor reads a color. The first two of 8 digits are the transparency.
//
// Parameters:
//   - color: the function writes the color here, if the text is correct.
//   - text: the color, such as "#FF0000" or "#80FF0000".
func setUniversalColor(color *uint32, text string) {
	if digits, ok := strings.CutPrefix(text, "#"); ok {
		if v, err := strconv.ParseUint(digits, 16, 32); err == nil {
			*color = ass.Color(uint8(v>>16), uint8(v>>8), uint8(v), 255-uint8(v>>24))
		}
	}
}

// setPosition changes the position to that of an element.
//
// Parameters:
//   - n: the element.
func (s *universalStyle) setPosition(n *xmltree.Node) {
	for i := range n.Attributes {
		value := strings.ToLower(strings.TrimSpace(n.Attributes[i].Value))
		switch strings.ToLower(n.Attributes[i].Name.Local) {
		case "alignment":
			for i, name := range []string{"bottom", "middle", "top"} {
				side, ok := strings.CutPrefix(value, name)
				if !ok {
					continue
				}
				for j, name := range []string{"left", "center", "right"} {
					if side == name {
						s.vertical, s.horizontal = i, j
					}
				}
			}
		case "horizontal-margin":
			s.marginX, s.hasMargins = value, true
		case "vertical-margin":
			s.marginY, s.hasMargins = value, true
		}
	}
}

// place calculates the area for the text from the margins.
//
// Parameters:
//   - r: the reader.
func (s *universalStyle) place(r *universalReader) layout {
	l := s.layout
	if !s.hasMargins {
		return l
	}
	// part returns a margin as a part of the size of the screen.
	part := func(text string, size float64) float64 {
		number, isPercent := strings.CutSuffix(text, "%")
		value, err := strconv.ParseFloat(strings.TrimSpace(number), 64)
		switch {
		case err != nil || !(math.Abs(value) < 1e5):
			return 0
		case isPercent:
			return value / 100
		}
		return value / size
	}
	width, height := r.width, r.height
	if width == 0 {
		width, height = ass.DefaultWidth, ass.DefaultHeight
	}
	x, y := part(s.marginX, width), part(s.marginY, height)
	l.x, l.y, l.width, l.height, l.hasPosition = x, y, 1-2*x, 1-2*y, true
	return l
}

// read implements [reader].
func (r *universalReader) read(p *avcodec.Packet) ([]screen, error) {
	data := bytes.TrimRight(p.Data, "\x00")
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	// The packet is a part of a document. It thus does not have a root.
	d, err := xmltree.Parse(bytes.Join([][]byte{[]byte("<subtitle>"), data, []byte("</subtitle>")}, nil))
	if d == nil {
		return nil, err
	}
	var s screen
	for _, n := range d.Root.Children {
		if name := strings.ToLower(n.Name); name != "text" && name != "karaoke" {
			continue // An image is an attachment of the file, and the decoder does not get it.
		}
		style, known := r.styles[strings.ToLower(n.Attribute("", "style"))]
		if !known {
			style = r.styles[usualStyle]
		}
		style.setPosition(n)
		text := newFlow()
		style.add(r, text, n)
		if content := text.String(); content != "" {
			s.texts = append(s.texts, style.place(r).markup()+content)
		}
	}
	return []screen{s}, nil
}

// add adds the text of an element.
//
// Parameters:
//   - r: the reader.
//   - text: the text of the event.
//   - n: the element.
func (s universalStyle) add(r *universalReader, text *flow, n *xmltree.Node) {
	for _, child := range n.Children {
		inner := s
		switch strings.ToLower(child.Name) {
		case "":
			text.add(child.Text, s.look, false)
			continue
		case "br":
			text.newLine()
			continue
		case "b":
			inner.look.Bold = true
		case "i":
			inner.look.Italic = true
		case "u":
			inner.look.Underline = true
		case "font":
			inner.setFont(r, child)
		}
		inner.add(r, text, child)
	}
}
