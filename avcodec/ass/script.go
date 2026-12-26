// Header and events of ASS scripts
// Copyright (c) 2010 Aurelien Jacobs <aurel@gnuage.org>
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

// Ported to Go from libavcodec/ass_split.c in FFmpeg 9.1.

package ass

import (
	"strings"

	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

// Script contains the values from the header of a script that encoders use.
type Script struct {
	Width, Height int // The size of the screen to which the positions and the sizes refer. Zero if it is not known.
	Styles        []Style
}

// Style is a style of a script. The colors have the same bits as in [Header].
type Style struct {
	Name, Font                                        string
	FontSize                                          int
	Primary, Secondary, Outline, Back                 uint32
	Bold, Italic, Underline                           int // Zero if the property is off.
	BorderStyle, Alignment, MarginL, MarginR, MarginV int
}

// Event is one event of a script.
type Event struct {
	Order, Layer              int
	Style, Speaker            string
	MarginL, MarginR, MarginV int
	Effect, Text              string
}

// field is a value in a line of a script. The function set reads it from the start of the text. The length is the number of
// characters before the next field.
type field[T any] struct {
	name string
	set  func(target *T, text string, length int)
}

// word returns the function for a field with text.
//
// Parameters:
//   - of: the function that returns the variable.
func word[T any](of func(*T) *string) func(*T, string, int) {
	return func(target *T, text string, length int) { *of(target) = text[:length] }
}

// number returns the function for a field with an integer. The parameter is that of [word].
func number[T any](of func(*T) *int) func(*T, string, int) {
	return func(target *T, text string, _ int) { cscan.Scan(text, "%d", of(target)) }
}

// color returns the function for a field with a color.
//
// Parameters:
//   - of: the function that returns the variable.
func color(of func(*Style) *uint32) func(*Style, string, int) {
	return func(target *Style, text string, _ int) {
		var value int
		if cscan.Scan(text, "&H%8x", &value) == 1 || cscan.Scan(text, "%d", &value) == 1 {
			*of(target) = uint32(value)
		}
	}
}

// ignored is the function for a field that no encoder uses.
func ignored[T any](*T, string, int) {}

// section is a type of section in a script.
type section struct {
	name   string
	prefix string // The start of a line with values. It is empty if each line has one value.
	fields []field[Style]
}

// These are the positions in the list of sections.
const (
	noSection = iota - 1
	infoSection
	stylesSection
	oldStylesSection
	eventsSection
)

// formatPrefix is the start of the line that gives the order of the fields.
const formatPrefix = "Format"

// alignmentOf converts the alignment in an SSA style to that of an ASS style.
//
// Parameters:
//   - style, text: refer to [field].
func alignmentOf(style *Style, text string, _ int) {
	var a int
	if cscan.Scan(text, "%d", &a) == 1 {
		if style.Alignment = a + (a&4)>>1; a&8 != 0 {
			style.Alignment -= 5
		}
	}
}

// infoFields lists the values in the first section.
var infoFields = []field[Script]{
	{"ScriptType", ignored[Script]}, {"Collisions", ignored[Script]},
	{"PlayResX", number(func(s *Script) *int { return &s.Width })},
	{"PlayResY", number(func(s *Script) *int { return &s.Height })},
	{"Timer", ignored[Script]},
}

// sections lists the sections. The fields of the events in a header have no use.
var sections = [...]section{
	infoSection: {name: "Script Info"},
	stylesSection: {name: "V4+ Styles", prefix: "Style", fields: styleFields("OutlineColour",
		number(func(s *Style) *int { return &s.Alignment }), "Underline", "StrikeOut", "ScaleX", "ScaleY", "Spacing", "Angle")},
	oldStylesSection: {name: "V4 Styles", prefix: "Style", fields: styleFields("TertiaryColour", alignmentOf)},
	eventsSection:    {name: "Events", prefix: "Dialogue"},
}

// styleFields returns the fields of a style.
//
// Parameters:
//   - outline: the name of the color of the outline.
//   - alignment: the function for the alignment.
//   - extra: the names of the fields that only ASS has.
func styleFields(outline string, alignment func(*Style, string, int), extra ...string) []field[Style] {
	list := []field[Style]{
		{"Name", word(func(s *Style) *string { return &s.Name })},
		{"Fontname", word(func(s *Style) *string { return &s.Font })},
		{"Fontsize", number(func(s *Style) *int { return &s.FontSize })},
		{"PrimaryColour", color(func(s *Style) *uint32 { return &s.Primary })},
		{"SecondaryColour", color(func(s *Style) *uint32 { return &s.Secondary })},
		{outline, color(func(s *Style) *uint32 { return &s.Outline })},
		{"BackColour", color(func(s *Style) *uint32 { return &s.Back })},
		{"Bold", number(func(s *Style) *int { return &s.Bold })},
		{"Italic", number(func(s *Style) *int { return &s.Italic })},
	}
	for _, name := range extra {
		f := field[Style]{name, ignored[Style]}
		if name == "Underline" {
			f.set = number(func(s *Style) *int { return &s.Underline })
		}
		list = append(list, f)
	}
	list = append(list,
		field[Style]{"BorderStyle", number(func(s *Style) *int { return &s.BorderStyle })},
		field[Style]{"Outline", ignored[Style]}, field[Style]{"Shadow", ignored[Style]}, field[Style]{"Alignment", alignment},
		field[Style]{"MarginL", number(func(s *Style) *int { return &s.MarginL })},
		field[Style]{"MarginR", number(func(s *Style) *int { return &s.MarginR })},
		field[Style]{"MarginV", number(func(s *Style) *int { return &s.MarginV })},
	)
	if len(extra) == 0 {
		list = append(list, field[Style]{"AlphaLevel", ignored[Style]})
	}
	return append(list, field[Style]{"Encoding", ignored[Style]})
}

// scriptParser reads the header of a script.
type scriptParser struct {
	Script
	section int
	orders  [len(sections)][]int // The fields in each line of a section. The number -1 is a field that is not known.
}

// ParseScript reads the header of a script.
//
// Parameters:
//   - header: the header. It ends at the first zero byte.
func ParseScript(header []byte) *Script {
	p := &scriptParser{section: noSection}
	rest := strings.TrimPrefix(BeforeZero(string(header)), "\uFEFF")
	for rest != "" {
		var name string
		var after byte
		if cscan.Scan(rest, "[%15[0-9A-Za-z+ ]]%c", &name, &after) != 2 {
			rest = nextLine(rest)
			continue
		}
		rest = nextLine(rest)
		for i := range sections {
			if sections[i].name == name {
				p.section = i
				rest = p.readSection(rest)
				break
			}
		}
	}
	return &p.Script
}

// nextLine returns the text after the first line.
//
// Parameters:
//   - text: the text.
func nextLine(text string) string {
	_, rest, _ := strings.Cut(text, "\n")
	return rest
}

// before returns the number of characters before one of the given characters.
//
// Parameters:
//   - text: the text.
//   - characters: the characters to find.
func before(text, characters string) int {
	if i := strings.IndexAny(text, characters); i >= 0 {
		return i
	}
	return len(text)
}

// hasPrefix tells if a line starts with a name and a colon.
//
// Parameters:
//   - line: the line.
//   - name: the name.
func hasPrefix(line, name string) bool {
	rest, found := strings.CutPrefix(line, name)
	return found && strings.HasPrefix(rest, ":")
}

// readSection reads the lines of one section and returns the text after it.
//
// Parameters:
//   - text: the text after the line with the name of the section.
func (p *scriptParser) readSection(text string) string {
	for ; text != "" && text[0] != '['; text = nextLine(text) {
		if text[0] == ';' || strings.HasPrefix(text, "!:") {
			continue
		}
		s := &sections[p.section]
		if name := text[:before(text, ":\r\n")]; strings.HasPrefix(text[len(name):], ":") && (s.prefix == "" || !strings.HasPrefix(s.prefix, name)) {
			// Some files have the lines of a different section here.
			for i := range sections {
				if prefix := sections[i].prefix; prefix != "" && strings.HasPrefix(prefix, name) {
					p.section, s = i, &sections[i]
					break
				}
			}
		}
		switch {
		case s.prefix == "":
			p.readInfo(text)
		case p.orders[p.section] == nil && hasPrefix(text, formatPrefix):
			p.readOrder(text[len(formatPrefix)+1:])
		case p.section != eventsSection && hasPrefix(text, s.prefix):
			p.readStyle(text[len(s.prefix)+1:])
		}
	}
	return text
}

// readInfo reads a line that has one value.
//
// Parameters:
//   - text: the text from the start of the line.
func (p *scriptParser) readInfo(text string) {
	name := text[:before(text, ":\r\n")]
	if !strings.HasPrefix(text[len(name):], ":") {
		return
	}
	for _, f := range infoFields {
		if strings.HasPrefix(f.name, name) {
			value := strings.TrimLeft(text[len(name)+1:], " ")
			f.set(&p.Script, value, before(value, "\r\n"))
			return
		}
	}
}

// readOrder reads the line that gives the order of the fields.
//
// Parameters:
//   - text: the text after the colon.
func (p *scriptParser) readOrder(text string) {
	order := []int{}
	for before(text, "\r\n") > 0 {
		text = strings.TrimLeft(text, " ")
		name := text[:before(text, ", \r\n")]
		position := -1
		for i, f := range sections[p.section].fields {
			if strings.HasPrefix(f.name, name) {
				position = i
				break
			}
		}
		order = append(order, position)
		text = strings.TrimLeft(strings.TrimPrefix(text[len(name):], ","), " ")
	}
	p.orders[p.section] = order
}

// readStyle reads a line with a style.
//
// Parameters:
//   - text: the text after the colon.
func (p *scriptParser) readStyle(text string) {
	fields := sections[p.section].fields
	if p.orders[p.section] == nil {
		for i := range fields {
			p.orders[p.section] = append(p.orders[p.section], i)
		}
	}
	style := Style{Font: DefaultFont}
	order := p.orders[p.section]
	for i := 0; i < len(order) && before(text, "\r\n") > 0; i++ {
		text = strings.TrimLeft(text, " ")
		end := ",\r\n"
		if i == len(order)-1 {
			end = "\r\n"
		}
		length := before(text, end)
		if order[i] >= 0 {
			fields[order[i]].set(&style, text, length)
		}
		if text = text[length:]; i < len(order)-1 && text != "" {
			text = text[1:]
		}
		text = strings.TrimLeft(text, " ")
	}
	p.Styles = append(p.Styles, style)
}

// Style returns the style with a name, or nil.
//
// Parameters:
//   - name: the name, or empty for the usual style.
func (s *Script) Style(name string) *Style {
	if name == "" {
		name = DefaultStyle
	}
	for i := range s.Styles {
		if s.Styles[i].Name == name {
			return &s.Styles[i]
		}
	}
	return nil
}

// eventFields lists the fields of an event.
var eventFields = []field[Event]{
	{"ReadOrder", number(func(e *Event) *int { return &e.Order })},
	{"Layer", number(func(e *Event) *int { return &e.Layer })},
	{"Style", word(func(e *Event) *string { return &e.Style })},
	{"Name", word(func(e *Event) *string { return &e.Speaker })},
	{"MarginL", number(func(e *Event) *int { return &e.MarginL })},
	{"MarginR", number(func(e *Event) *int { return &e.MarginR })},
	{"MarginV", number(func(e *Event) *int { return &e.MarginV })},
	{"Effect", word(func(e *Event) *string { return &e.Effect })},
	{"Text", word(func(e *Event) *string { return &e.Text })},
}

// ParseEvent reads an event. Refer to [Dialog].
//
// Parameters:
//   - text: the event.
func ParseEvent(text string) (e Event) {
	text = BeforeZero(text)
	for i, f := range eventFields {
		text = strings.TrimLeft(text, " ")
		length := len(text)
		if i < len(eventFields)-1 {
			length = before(text, ",")
		}
		f.set(&e, text, length)
		text = strings.TrimPrefix(text[length:], ",")
	}
	return e
}
