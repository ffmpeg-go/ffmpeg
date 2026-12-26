// 3GPP Timed Text subtitle encoder
// Copyright (c) 2012 Philip Langdale <philipl@overt.org>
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

// Ported to Go from libavcodec/movtextenc.c in FFmpeg 9.1.

package textsub

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	registerEncoder(movTextName, movTextLongName, avcodec.MovText, newMovTextWriter, "height")
}

// movTextWriter writes 3GPP Timed Text. The text comes first, and the styles for its parts come after it.
type movTextWriter struct {
	plainWriter
	script   *ass.Script
	scale    float64  // The number of pixels of the video for each pixel of the script.
	fonts    []string // The number of a font is its position plus one.
	usual    movTextStyle
	event    *ass.Style // The style of the event. It is nil if the script does not have that style.
	position uint16     // The number of characters.

	// The writer collects the changes of the style at one position in last. It is complete when more text comes after it.
	last   movTextRange
	ranges []movTextRange

	// A packet can have one part with a different secondary color.
	hasHighlight, hasHighlightColor bool
	highlightStart, highlightEnd    uint16
	highlightColor                  uint32
}

// newMovTextWriter implements [newWriter].
func newMovTextWriter(stream *avcodec.Parameters, script *ass.Script, options *avutil.Options) (writer, error) {
	w := &movTextWriter{script: script, scale: 1, usual: movTextStyle{font: 1, size: 18, color: 0xFFFFFFFF}}
	if height := options.Int("height", 0, 0, math.MaxInt32); height != 0 && script.Height != 0 {
		w.scale = float64(height) / float64(script.Height)
	}
	style := script.Style(ass.DefaultStyle)
	if style == nil && len(script.Styles) > 0 {
		style = &script.Styles[0]
	}
	var back uint32
	if style == nil {
		w.fonts = []string{"Serif"}
	} else {
		w.usual.size = uint8(w.sizeOf(style.FontSize))
		w.usual.flags = movTextFlags(style)
		w.usual.color = movTextColor(style.Primary)
		back = movTextColor(style.Back)
		w.fonts = []string{style.Font}
		for _, s := range script.Styles {
			if !slices.Contains(w.fonts, s.Font) {
				w.fonts = append(w.fonts, s.Font)
			}
		}
	}
	stream.Extradata = w.header(back)
	return w, nil
}

// header returns the header of the stream.
//
// Parameters:
//   - back: the color of the background.
func (w *movTextWriter) header(back uint32) []byte {
	b := binary.BigEndian.AppendUint32(nil, 0)
	b = append(b, 1, 0xFF) // The text is in the middle of the line and at the bottom of the screen.
	b = binary.BigEndian.AppendUint32(b, back)
	b = append(b, make([]byte, 8)...) // The area for the text. It is the full screen.
	b = movTextRange{movTextStyle: w.usual}.appendTo(b)
	size := len(b)
	b = append(b, "\x00\x00\x00\x00ftab"...)
	b = binary.BigEndian.AppendUint16(b, uint16(len(w.fonts)))
	for i, name := range w.fonts {
		b = binary.BigEndian.AppendUint16(b, uint16(i+1))
		b = append(append(b, uint8(len(name))), name...)
	}
	binary.BigEndian.PutUint32(b[size:], uint32(len(b)-size))
	return b
}

// movTextFlags returns the properties of a style.
//
// Parameters:
//   - s: the style.
func movTextFlags(s *ass.Style) (flags uint8) {
	for i, value := range []int{s.Bold, s.Italic, s.Underline} {
		if value != 0 {
			flags |= 1 << i
		}
	}
	return flags
}

// movTextColor converts the color of a script. It is the opposite of [scriptColor].
//
// Parameters:
//   - color: the color.
func movTextColor(color uint32) uint32 { return swapColor(color)<<8 | ^color>>24 }

// appendTo adds the range to a packet or a header.
//
// Parameters:
//   - b: the data to extend.
func (r movTextRange) appendTo(b []byte) []byte {
	b = binary.BigEndian.AppendUint16(b, r.start)
	b = binary.BigEndian.AppendUint16(b, r.end)
	b = binary.BigEndian.AppendUint16(b, r.font)
	b = append(b, r.flags, r.size)
	return binary.BigEndian.AppendUint32(b, r.color)
}

// sizeOf converts the size of a font to pixels of the video.
//
// Parameters:
//   - size: the size in the script.
func (w *movTextWriter) sizeOf(size int) int { return int(int32(float64(float64(size)*w.scale) + 0.5)) }

// startPacket implements [writer]. The first two bytes are for the size of the text.
func (w *movTextWriter) startPacket(*avutil.Frame) {
	w.buffer = append(w.buffer, 0, 0)
	w.position, w.ranges, w.hasHighlight, w.hasHighlightColor = 0, w.ranges[:0], false, false
}

// startEvent implements [writer].
func (w *movTextWriter) startEvent(script *ass.Script, style string) {
	w.event = script.Style(style)
	w.apply(w.event)
}

// split completes the last range if there is text after its start. If its style is the usual one, the function removes it.
func (w *movTextWriter) split() {
	if w.last.start == w.position {
		return
	}
	if w.last.movTextStyle != w.usual {
		w.last.end = w.position
		w.ranges = append(w.ranges, w.last)
	}
	w.last = movTextRange{start: w.position, movTextStyle: w.usual}
}

// change starts a range with a different style. If the style is the same, the function has no effect.
//
// Parameters:
//   - set: the function that changes the style.
func (w *movTextWriter) change(set func(s *movTextStyle)) {
	style := w.last.movTextStyle
	if set(&style); style != w.last.movTextStyle {
		w.split()
		set(&w.last.movTextStyle)
	}
}

// apply changes all properties to those of a style.
//
// Parameters:
//   - style: the style, or nil for the usual one.
func (w *movTextWriter) apply(style *ass.Style) {
	if style == nil {
		w.split()
		return
	}
	w.change(func(s *movTextStyle) { s.flags |= movTextFlags(style) })
	w.setColor(movTextColor(style.Primary))
	w.setOpacity(uint8(^style.Primary >> 24))
	w.FontSize(style.FontSize)
	w.setFont(style.Font)
}

// setColor changes the color and keeps the opacity.
//
// Parameters:
//   - color: the color.
func (w *movTextWriter) setColor(color uint32) {
	w.change(func(s *movTextStyle) { s.color = color&^0xFF | s.color&0xFF })
}

// setOpacity changes the opacity of the color.
//
// Parameters:
//   - opacity: the opacity.
func (w *movTextWriter) setOpacity(opacity uint8) {
	w.change(func(s *movTextStyle) { s.color = s.color&^0xFF | uint32(opacity) })
}

// Text implements [ass.Receiver].
func (w *movTextWriter) Text(text string) {
	w.plainWriter.Text(text)
	w.position += uint16(countCharacters(text))
}

// countCharacters returns the number of characters. If a byte is not the start of a character, the result is the number of bytes.
//
// Parameters:
//   - text: the text in UTF-8.
func countCharacters(text string) (count int) {
	for i := 0; i < len(text); count++ {
		size := bits.LeadingZeros8(^text[i])
		if size == 1 || size > 4 {
			return len(text)
		}
		i += max(size, 1)
	}
	return count
}

// NewLine implements [ass.Receiver].
func (w *movTextWriter) NewLine(isForced bool) {
	w.plainWriter.NewLine(isForced)
	w.position++
}

// Switch implements [ass.Receiver].
func (w *movTextWriter) Switch(property byte, state ass.State) {
	var flag uint8
	switch property {
	case 'b':
		flag = movTextBold
	case 'i':
		flag = movTextItalic
	case 'u':
		flag = movTextUnderline
	}
	switch {
	case state == ass.On && !w.last.has(flag):
		w.split() // As in C, strikeout also starts a range.
		w.last.flags |= flag
	case state == ass.Off && w.last.has(flag):
		w.split()
		w.last.flags &^= flag
	}
}

// Color implements [ass.Receiver].
func (w *movTextWriter) Color(color uint32, number int) {
	color = swapColor(color) << 8
	switch number {
	case 1:
		w.setColor(color)
	case 2:
		if w.startHighlight() {
			w.highlightColor = color | w.highlightColor&0xFF
		}
	}
}

// Alpha implements [ass.Receiver].
func (w *movTextWriter) Alpha(alpha, number int) {
	switch number {
	case 1:
		w.setOpacity(uint8(255 - alpha))
	case 2:
		if w.startHighlight() {
			w.highlightColor = w.highlightColor&^0xFF | uint32(255-alpha)
		}
	}
}

// startHighlight prepares the change of the secondary color. The result is false if the color changed before. In that condition,
// the part with a different color ends at the present position.
func (w *movTextWriter) startHighlight() bool {
	if !w.hasHighlightColor {
		w.highlightColor = w.last.color
	}
	if w.hasHighlight && w.highlightStart != w.position {
		w.highlightEnd = w.position
		return false
	}
	w.hasHighlight, w.hasHighlightColor, w.highlightStart = true, true, w.position
	return true
}

// Font implements [ass.Receiver].
func (w *movTextWriter) Font(name string) {
	if name == "" {
		name = w.fonts[0]
	}
	w.setFont(name)
}

// setFont changes the font. A font that is not in the table becomes the first one.
//
// Parameters:
//   - name: the name of the font.
func (w *movTextWriter) setFont(name string) {
	number := uint16(max(slices.Index(w.fonts, name), 0) + 1)
	w.change(func(s *movTextStyle) { s.font = number })
}

// FontSize implements [ass.Receiver].
func (w *movTextWriter) FontSize(size int) {
	size = w.sizeOf(size)
	if int(w.last.size) != size { // A size of more than 255 starts a range each time, as in C.
		w.split()
		w.last.size = uint8(size)
	}
}

// Reset implements [ass.Receiver].
func (w *movTextWriter) Reset(style string) {
	if style == "" {
		w.apply(w.event)
	} else {
		w.apply(w.script.Style(style))
	}
}

// End implements [ass.Receiver].
func (w *movTextWriter) End() { w.split() }

// endPacket implements [writer]. It adds the styles.
func (w *movTextWriter) endPacket() error {
	size := len(w.buffer) - 2
	if size > math.MaxUint16 {
		return fmt.Errorf("a text with %d bytes is too long for %s", size, movTextName)
	}
	binary.BigEndian.PutUint16(w.buffer, uint16(size))
	if len(w.ranges) > 0 {
		w.startBox("styl", 2+len(w.ranges)*movTextRangeSize)
		w.buffer = binary.BigEndian.AppendUint16(w.buffer, uint16(len(w.ranges)))
		for _, r := range w.ranges {
			w.buffer = r.appendTo(w.buffer)
		}
	}
	w.last = movTextRange{movTextStyle: w.usual}
	if w.hasHighlight {
		w.startBox("hlit", 4)
		w.buffer = binary.BigEndian.AppendUint16(w.buffer, w.highlightStart)
		w.buffer = binary.BigEndian.AppendUint16(w.buffer, w.highlightEnd)
		w.startBox("hclr", 4)
		w.buffer = binary.BigEndian.AppendUint32(w.buffer, w.highlightColor)
	}
	if len(w.buffer) == 2 {
		w.buffer = w.buffer[:0]
	}
	return nil
}

// startBox adds the start of a box.
//
// Parameters:
//   - kind: the type, which has four characters.
//   - size: the size of the contents.
func (w *movTextWriter) startBox(kind string, size int) {
	w.buffer = append(binary.BigEndian.AppendUint32(w.buffer, uint32(8+size)), kind...)
}
