// Override codes in ASS events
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

// Receiver gets the parts of the text of an event. An encoder can embed [Ignorer] and define only the methods that it needs.
type Receiver interface {
	// Text gets text without markup.
	Text(text string)
	// NewLine gets a line break. The parameter is false if a player can ignore the line break.
	NewLine(forced bool)
	// Switch changes a property of the text: 'b' is bold, 'i' is italic, 'u' is underline and 's' is strikeout.
	Switch(property byte, state State)
	// Color changes a color. The number is 1 for the text, 2 for text before its karaoke time, 3 for the outline and 4 for the
	// shadow. The number 0 is a code without a number, which is for the text. The color is [NoColor] for that of the style.
	Color(color uint32, number int)
	// Alpha changes the transparency of a color. The numbers are those of Color. The value is -1 for that of the style.
	Alpha(alpha, number int)
	// Font changes the font. The name is empty for that of the style.
	Font(name string)
	// FontSize changes the size of the font. The size is -1 for that of the style.
	FontSize(size int)
	// Alignment changes the position on the screen. It has the numbers of the keys on a keypad, or -1 for that of the style.
	Alignment(position int)
	// Reset removes all changes and selects a style. The name is empty for the style of the event.
	Reset(style string)
	// Move moves the text from the first position to the second position. The times are in milliseconds, or -1.
	Move(fromX, fromY, toX, toY, start, end int)
	// Origin changes the point around which the text rotates.
	Origin(x, y int)
	// Karaoke gives the duration of the next text in units of 10 milliseconds.
	Karaoke(duration int)
	// End shows that there is no more text.
	End()
}

// State is the parameter of a code that changes a property.
type State int

// These are the values of [State].
const (
	On State = iota
	Off
	OfStyle // The state that the style has.
)

// NoColor is the color of the style.
const NoColor uint32 = 0xFFFFFFFF

// Ignorer is a [Receiver] that ignores all codes and line breaks.
type Ignorer struct{}

// NewLine implements [Receiver].
func (Ignorer) NewLine(bool) {}

// Switch implements [Receiver].
func (Ignorer) Switch(byte, State) {}

// Color implements [Receiver].
func (Ignorer) Color(uint32, int) {}

// Alpha implements [Receiver].
func (Ignorer) Alpha(int, int) {}

// Font implements [Receiver].
func (Ignorer) Font(string) {}

// FontSize implements [Receiver].
func (Ignorer) FontSize(int) {}

// Alignment implements [Receiver].
func (Ignorer) Alignment(int) {}

// Reset implements [Receiver].
func (Ignorer) Reset(string) {}

// Move implements [Receiver].
func (Ignorer) Move(int, int, int, int, int, int) {}

// Origin implements [Receiver].
func (Ignorer) Origin(int, int) {}

// Karaoke implements [Receiver].
func (Ignorer) Karaoke(int) {}

// End implements [Receiver].
func (Ignorer) End() {}

// Read divides the text of an event into plain text and codes. If a block of codes has no end, the function stops, and does not
// call the method End.
//
// Parameters:
//   - text: the text.
//   - r: the receiver.
func Read(text string, r Receiver) {
	start := 0 // The start of the plain text that the receiver did not get.
	flush := func(end int) {
		if end > start {
			r.Text(text[start:end])
		}
	}
	for i := 0; i < len(text); {
		switch rest := text[i:]; {
		case strings.HasPrefix(rest, `\n`), strings.HasPrefix(rest, `\N`):
			flush(i)
			r.NewLine(rest[1] == 'N')
			i += 2
			start = i
		case strings.HasPrefix(rest, `{\`):
			flush(i)
			i++
			for i < len(text) && text[i] == '\\' {
				i += readCode(text[i:], r)
			}
			if i >= len(text) || text[i] != '}' {
				return
			}
			i++
			start = i
		default:
			i++
		}
	}
	flush(len(text))
	r.End()
}

// ends is the format of the character after a code: the start of the next code, or the end of the block.
const ends = `%*1[\}]%n`

// scan reads a code with the function [cscan.Scan]. The result is false if the text does not have the format.
//
// Parameters:
//   - text: the text from the start of the code.
//   - size: gets the number of characters in the code and the character after it.
//   - format: the format without the character after the code.
//   - values: the variables.
func scan(text string, size *int, format string, values ...any) bool {
	*size = 0
	cscan.Scan(text, format+ends, append(values, size)...)
	return *size > 0
}

// readCode reads one code and returns the number of characters in it.
//
// Parameters:
//   - text: the text from the start of the code.
//   - r: the receiver.
func readCode(text string, r Receiver) int {
	var size int
	var name string
	color, alpha, duration := int(NoColor), -1, 0
	number, fontSize, alignment := 0, -1, -1
	var x1, y1, x2, y2 int
	t1, t2 := -1, -1
	switch {
	case scanSwitch(text, &size, r):
		return size
	case scan(text, &size, `\c`), scan(text, &size, `\c&H%x&`, &color),
		scan(text, &size, `\%1[1234]c`, &name), scan(text, &size, `\%1[1234]c&H%x&`, &name, &color):
		cscan.Scan(name, "%d", &number)
		r.Color(uint32(color), number)
	case scan(text, &size, `\alpha`), scan(text, &size, `\alpha&H%2x&`, &alpha),
		scan(text, &size, `\%1[1234]a`, &name), scan(text, &size, `\%1[1234]a&H%2x&`, &name, &alpha):
		cscan.Scan(name, "%d", &number)
		r.Alpha(alpha, number)
	case scan(text, &size, `\fn`), scan(text, &size, `\fn%127[^\}]`, &name):
		r.Font(name)
	case scan(text, &size, `\fs`), scan(text, &size, `\fs%u`, &fontSize):
		r.FontSize(int(int32(fontSize)))
	case scan(text, &size, `\a`), scan(text, &size, `\a%2u`, &alignment),
		scan(text, &size, `\an`), scan(text, &size, `\an%1u`, &alignment):
		if alignment != -1 && text[2] != 'n' {
			alignment = fromOldAlignment(alignment)
		}
		r.Alignment(alignment)
	case scan(text, &size, `\r`), scan(text, &size, `\r%127[^\}]`, &name):
		r.Reset(name)
	case scan(text, &size, `\move(%d,%d,%d,%d)`, &x1, &y1, &x2, &y2),
		scan(text, &size, `\move(%d,%d,%d,%d,%d,%d)`, &x1, &y1, &x2, &y2, &t1, &t2):
		r.Move(x1, y1, x2, y2, t1, t2)
	case scan(text, &size, `\pos(%d,%d)`, &x1, &y1):
		r.Move(x1, y1, x1, y1, -1, -1)
	case scan(text, &size, `\org(%d,%d)`, &x1, &y1):
		r.Origin(x1, y1)
	case scan(text, &size, `\kf%u`, &duration), scan(text, &size, `\ko%u`, &duration), scan(text, &size, `\%*1[kK]%u`, &duration):
		r.Karaoke(duration)
	default:
		return before(text[1:], `\}`) + 1 // The code is not known.
	}
	return size - 1
}

// scanSwitch reads a code that changes a property, such as \b1. The number after the letter can be missing.
//
// Parameters:
//   - text: the text from the start of the code.
//   - size: gets the number of characters in the code.
//   - r: the receiver.
//
// The result is false if the text has a different code.
func scanSwitch(text string, size *int, r Receiver) bool {
	if len(text) < 3 || strings.IndexByte("bisu", text[1]) < 0 {
		return false
	}
	state := OfStyle
	switch *size = 3; text[2] {
	case '0':
		state = Off
	case '1':
		state = On
	case '\\', '}':
		*size = 2
	default:
		return false
	}
	r.Switch(text[1], state)
	return true
}

// fromOldAlignment converts the numbers of SSA to those of the keys on a keypad.
//
// Parameters:
//   - a: the number. Its two lowest bits are the horizontal position.
func fromOldAlignment(a int) int {
	switch {
	case a&4 != 0:
		return a&3 + 6
	case a&8 != 0:
		return a&3 + 3
	}
	return a & 3
}
