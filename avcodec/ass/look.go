// Text with properties, and the ASS markup for it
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

package ass

import (
	"fmt"
	"strings"
)

// Look contains the properties of the text in an event. The colors have the same bits as in [Header].
type Look struct {
	Bold, Italic, Underline, Strikeout bool

	Font           string
	Size           int
	Color, Outline uint32
	Border         int // The width of the outline.
}

// NewLook returns the properties of the usual style.
func NewLook() Look {
	return Look{Font: DefaultFont, Size: DefaultFontSize, Color: DefaultColor, Border: defaultBorder}
}

// defaultBorder is the width of the outline in the usual style.
const defaultBorder = 1

// Change returns the markup that changes one look to another one. It is empty if they are equal.
//
// Parameters:
//   - before: the look of the text before this text.
func (l Look) Change(before Look) string {
	var b strings.Builder
	// change adds a code if a property is different.
	change := func(isDifferent bool, format string, value any) {
		if isDifferent {
			fmt.Fprintf(&b, format, value)
		}
	}
	// flag adds the code of a property that is on or off.
	flag := func(code string, now, before bool) {
		value := 0
		if now {
			value = 1
		}
		change(now != before, `\`+code+`%d`, value)
	}
	flag("b", l.Bold, before.Bold)
	flag("i", l.Italic, before.Italic)
	flag("u", l.Underline, before.Underline)
	flag("s", l.Strikeout, before.Strikeout)
	change(l.Font != before.Font, `\fn%s`, l.Font)
	change(l.Size != before.Size, `\fs%d`, l.Size)

	const rgb = 1<<24 - 1
	change(l.Color&rgb != before.Color&rgb, `\1c&H%06X&`, l.Color&rgb)
	change(l.Color>>24 != before.Color>>24, `\1a&H%02X&`, l.Color>>24)
	change(l.Outline&rgb != before.Outline&rgb, `\3c&H%06X&`, l.Outline&rgb)
	change(l.Outline>>24 != before.Outline>>24, `\3a&H%02X&`, l.Outline>>24)
	change(l.Border != before.Border, `\bord%d`, l.Border)
	if b.Len() == 0 {
		return ""
	}
	return "{" + b.String() + "}"
}

// Color converts a color to the format of ASS.
//
// Parameters:
//   - red, green, blue: the color.
//   - alpha: 255 for a color that covers the image, or 0 for a color that is not visible.
func Color(red, green, blue, alpha uint8) uint32 {
	return uint32(255-alpha)<<24 | uint32(blue)<<16 | uint32(green)<<8 | uint32(red)
}

// Text makes the text of an event from parts with different looks. It has no line breaks at its start and at its end.
type Text struct {
	b      strings.Builder
	last   Look
	breaks int // The line breaks before the next part.
}

// NewText makes an empty text.
//
// Parameters:
//   - usual: the look of the style that the event has.
func NewText(usual Look) *Text { return &Text{last: usual} }

// Add adds a part to the text.
//
// Parameters:
//   - text: plain text. A line feed starts a new line.
//   - look: the properties.
func (t *Text) Add(text string, look Look) {
	for i, line := range strings.Split(text, "\n") {
		if i > 0 {
			t.NewLine()
		}
		if line == "" {
			continue
		}
		t.b.WriteString(strings.Repeat(`\N`, t.breaks))
		t.breaks = 0
		t.b.WriteString(look.Change(t.last))
		t.last = look
		t.b.WriteString(Escape(line, "", false))
	}
}

// NewLine starts a new line.
func (t *Text) NewLine() {
	if t.b.Len() > 0 {
		t.breaks++
	}
}

// AtLineStart tells if the current line is empty.
func (t *Text) AtLineStart() bool { return t.b.Len() == 0 || t.breaks > 0 }

// String returns the text with its markup.
func (t *Text) String() string { return t.b.String() }
