// Decoder for analog captions (CEA-608)
// Copyright (c) 2015 Anshul Maheshwari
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

// Ported to Go from libavcodec/ccaption_dec.c in FFmpeg 9.1.

package captions

import (
	"fmt"
	"math"
	"math/bits"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the options of the decoder.
const (
	optionLatency = "real_time_latency_msec"
	optionField   = "data_field"
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "cc_dec", LongName: "Closed Captions (EIA-608 / CEA-708)", ID: "eia_608", Type: avcodec.Subtitle,
			Options: []string{optionRealTime, optionLatency, optionField, ass.BitExact}, Preferred: true,
		},
		New: newAnalogDecoder,
	})
}

// These are the limits of a screen with analog captions.
const (
	analogRows    = 15
	analogColumns = 32
)

// captionMode is the method by which a program shows the captions.
type captionMode uint8

// These are the values of [captionMode].
const (
	popOn   captionMode = iota // The text goes to a screen that is not visible. A command then shows the full screen.
	paintOn                    // Each character is visible immediately.
	rollUp                     // A new line moves the other lines up.
	textMode
)

// captionColor is a color.
type captionColor uint8

// These are the values of [captionColor].
const (
	captionWhite captionColor = iota
	captionGreen
	captionBlue
	captionCyan
	captionRed
	captionYellow
	captionMagenta
	captionBlack
)

// colorCodes contains the colors in the format of ASS.
var colorCodes = [...]string{"FFFFFF", "00FF00", "FF0000", "FFFF00", "0000FF", "00FFFF", "FF00FF", "000000"}

// captionFont is a set of properties of the characters.
type captionFont uint8

// These are the bits of [captionFont].
const (
	fontItalic captionFont = 1 << iota
	fontUnderlined
)

// startMarkup and endMarkup contain the ASS codes that start and end each font.
var (
	startMarkup = [4]string{"", `{\i1}`, `{\u1}`, `{\u1}{\i1}`}
	endMarkup   = [4]string{"", `{\i0}`, `{\u0}`, `{\u0}{\i0}`}
)

// characterSet is a table of characters.
type characterSet uint8

// These are the values of [characterSet].
const (
	setBasic characterSet = iota
	setSpecial
	setSpanish    // Characters for Spanish and French.
	setPortuguese // Characters for Portuguese, German and Danish.
)

// characterTables contains the characters that are different from ASCII.
var characterTables = [4]map[byte]rune{
	setBasic: {
		0x27: '’', 0x2A: 'á', 0x5C: 'é', 0x5E: 'í', 0x5F: 'ó', 0x60: 'ú', 0x7B: 'ç', 0x7C: '÷', 0x7D: 'Ñ', 0x7E: 'ñ', 0x7F: '█',
	},
	setSpecial:    characterRow(0x30, "®°½¿™¢£♪à\u00A0èâêîôû"),
	setSpanish:    characterRow(0x20, "ÁÉÓÚÜü´¡*‘-©℠·“”ÀÂÇÈÊËëÎÏïÔÙùÛ«»"),
	setPortuguese: characterRow(0x20, `ÃãÍÌìÒòÕõ{}\^_|~ÄäÖöß¥¤¦ÅåØø┌┐└┘`),
}

// characterRow returns a table of characters whose codes come one after the other.
//
// Parameters:
//   - first: the first code.
//   - characters: the characters.
func characterRow(first byte, characters string) map[byte]rune {
	table := map[byte]rune{}
	for _, c := range characters {
		table[first] = c
		first++
	}
	return table
}

// analogCell is one character on the screen. The code zero is the end of the row.
type analogCell struct {
	code       byte
	set        characterSet
	color      captionColor
	background captionColor
	font       captionFont
}

// analogScreen is a screen with captions. A row keeps its old characters when it is not in use, and they can become visible
// again.
type analogScreen struct {
	rows [analogRows + 1][analogColumns + 1]analogCell // The last row is always empty. The last cell is the end of a row.
	used uint16                                        // The bits of the rows that are in use.
}

// analogDecoder decodes the captions of one field. Refer to [analogDecoder.show] for the times.
type analogDecoder struct {
	ass.Format
	realTime bool
	latency  int64 // The shortest time between two subtitles in real time, in microseconds.
	field    int   // The number of the field, or a negative number to select the first field that has data.

	screens      [2]analogScreen
	active       int // The visible screen.
	mode         captionMode
	rollRows     int
	row          int
	column       int
	cursor       analogCell // The properties of the next character.
	last         [2]byte    // The last command. A program sends each command two times.
	touched      bool       // The visible screen is different from the last subtitle.
	lastRealTime int64

	buffers      [2]string // The text of the screens.
	bufferIndex  int
	changed      bool     // A buffer has a new text.
	times        [2]int64 // The times of the last two changes, in microseconds.
	order        int      // The position of the next event.
	subtitle     avutil.Subtitle
	subtitleTime int64
}

// newAnalogDecoder makes a decoder for analog captions.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options of the decoder.
func newAnalogDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	header := ass.NewHeader()
	header.Font, header.BorderStyle = fontName, opaqueBox
	d := &analogDecoder{
		Format:   ass.Format{Stream: *stream},
		realTime: options.Bool(optionRealTime, false), latency: int64(options.Int(optionLatency, 200, 0, 500)) * 1000,
		field: options.NamedInt(optionField, -1, -1, 1, map[string]int{"auto": -1, "first": 0, "second": 1}),
		mode:  rollUp, rollRows: 2, row: 10, cursor: analogCell{background: captionBlack},
	}
	d.Stream.SubtitleHeader = header.Text(options.Bool(ass.BitExact, false))
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *analogDecoder) Decode(p *avcodec.Packet, emit func(*avutil.Frame) error) error {
	now := int64(avutil.NoTimestamp)
	if p != nil && p.PTS != avutil.NoTimestamp && p.TimeBase.Num != 0 {
		now = avutil.RescaleTime(p.PTS, p.TimeBase, avutil.Microseconds)
	}
	d.subtitle, d.subtitleTime = avutil.Subtitle{}, now
	if p == nil {
		d.finish()
	} else {
		for data := p.Data; len(data) > 0; data = data[min(captionSize, len(data)):] {
			var caption [captionSize]byte
			copy(caption[:], data)
			d.readCaption(caption, now)
		}
	}
	if d.realTime && d.touched && d.subtitleTime >= d.lastRealTime+d.latency {
		d.lastRealTime, d.touched = d.subtitleTime, false
		d.capture()
		d.changed = false
		d.addEvent(d.buffers[d.bufferIndex], math.MaxUint32)
	}
	if len(d.subtitle.Regions) == 0 {
		return nil
	}
	s := d.subtitle
	return emit(&avutil.Frame{PTS: d.subtitleTime, Subtitle: &s})
}

// finish shows the text that stays at the end of the stream.
func (d *analogDecoder) finish() {
	text := &d.buffers[1-d.bufferIndex]
	if d.realTime || *text == "" {
		return
	}
	d.subtitleTime = d.times[1]
	d.addEvent(*text, milliseconds(d.times))
	*text = ""
}

// addEvent adds an event to the subtitle of the packet.
//
// Parameters:
//   - text: the text.
//   - end: the duration of the subtitle in milliseconds.
func (d *analogDecoder) addEvent(text string, end uint32) {
	d.subtitle.Regions = append(d.subtitle.Regions, avutil.SubtitleRegion{Event: ass.Dialog(d.order, 0, "", "", text)})
	d.subtitle.End = end
	d.order++
}

// readCaption reads the two characters or the command of a caption.
//
// Parameters:
//   - caption: the caption.
//   - now: the time of the packet in microseconds.
func (d *analogDecoder) readCaption(caption [captionSize]byte, now int64) {
	const parity, solidBlock = 0x80, 0x7F
	field := int(caption[0] & 1)
	if d.field < 0 {
		d.field = field
	}
	kind, first, second := caption[0], caption[1], caption[2]
	if kind&captionValid == 0 || kind&kindMask >= kindContinue || bits.OnesCount8(second)%2 == 0 {
		return
	}
	if bits.OnesCount8(first)%2 == 0 {
		first = solidBlock // This byte is damaged.
	}
	isEmpty := (caption[1]|caption[2])&^parity == 0 && (kind == 0xFC || kind == 0xFD)
	if isEmpty || field != d.field {
		return
	}
	d.do(first&^parity, second&^parity)
	if d.changed {
		d.changed = false
		d.show(now)
	}
}

// show makes a subtitle after a change of the screen. In the usual mode, the decoder waits until the program removes the text
// from the screen. Thus the duration of the subtitle is known. In real time, each change gives a subtitle without a duration.
//
// Parameters:
//   - now: the time of the change in microseconds.
func (d *analogDecoder) show(now int64) {
	if !d.realTime && d.mode == popOn {
		d.bufferIndex = 1 - d.bufferIndex
	}
	d.times[0], d.times[1] = d.times[1], now
	text := d.buffers[d.bufferIndex]
	if text == "" && !d.realTime {
		return
	}
	end := uint32(math.MaxUint32)
	if !d.realTime {
		end = milliseconds(d.times)
	}
	d.subtitleTime = d.times[0]
	d.addEvent(text, end)
	d.lastRealTime, d.touched = d.subtitleTime, false
}

// milliseconds returns the duration between two times.
//
// Parameters:
//   - times: the times in microseconds.
func milliseconds(times [2]int64) uint32 {
	return uint32(avutil.RescaleTime(times[1]-times[0], avutil.Microseconds, avutil.Rational{Num: 1, Den: 1000}))
}

// writingScreen returns the screen that gets the characters.
func (d *analogDecoder) writingScreen() *analogScreen {
	if d.mode == popOn {
		return &d.screens[1-d.active]
	}
	return &d.screens[d.active]
}

// write puts a character on the screen.
//
// Parameters:
//   - s: the screen.
//   - code: the code of the character. Zero ends the row.
func (d *analogDecoder) write(s *analogScreen, code byte) {
	if d.column >= analogColumns {
		return
	}
	d.cursor.code = code
	s.rows[d.row][d.column] = d.cursor
	d.cursor.set = setBasic
	if code != 0 {
		d.column++
	}
}

// do does a command, or writes two characters.
//
// Parameters:
//   - high, low: the bytes without their parity bits.
func (d *analogDecoder) do(high, low byte) {
	command := [2]byte{high, low}
	if command == d.last {
		return
	}
	d.last = command
	switch {
	case high == 0x10 && low >= 0x40 && low < 0x60, high >= 0x11 && high <= 0x17 && low >= 0x40:
		d.moveCursor(high, low)
	case high == 0x11 && low >= 0x20 && low < 0x30, high == 0x17 && (low == 0x2E || low == 0x2F):
		d.setStyle(low - 0x20)
		s := d.writingScreen()
		s.used |= 1 << d.row
		d.write(s, ' ')
	case high == 0x10 && low >= 0x20 && low < 0x30:
		d.cursor.background = captionColor(low & 15 >> 1)
	case high == 0x14, high == 0x15, high == 0x1C:
		d.control(low)
	case high >= 0x11 && high <= 0x13:
		d.writePair(high, low)
	case high >= 0x20:
		d.writePair(high, low)
		d.last = [2]byte{} // The program can repeat characters.
	case high == 0x17 && low >= 0x21 && low <= 0x23:
		for range low - 0x20 {
			d.writePair(' ', 0)
		}
	}
}

// setStyle sets the color and the font of the next characters.
//
// Parameters:
//   - style: the number of the style, from 0 to 31. From 16, the style is white text with a distance from the left.
func (d *analogDecoder) setStyle(style byte) {
	const italicStyle, firstIndent = 7, 16
	d.cursor.color, d.cursor.font = captionColor(style>>1), 0
	if style>>1 == italicStyle {
		d.cursor.font = fontItalic
	}
	if style>>1 == italicStyle || style >= firstIndent {
		d.cursor.color = captionWhite
	}
	if style&1 != 0 {
		d.cursor.font |= fontUnderlined
	}
}

// moveCursor goes to a row, and sets the style.
//
// Parameters:
//   - high, low: the bytes of the command.
func (d *analogDecoder) moveCursor(high, low byte) {
	// The numbers start at 1. A command with a number of zero is not correct.
	rows := [16]int{11, 0, 1, 2, 3, 4, 12, 13, 14, 15, 5, 6, 7, 8, 9, 10}
	row := rows[high<<1&14|low>>5&1]
	if row == 0 {
		return
	}
	d.row, d.column = row-1, 0
	style := low & 31
	d.setStyle(style)
	d.cursor.set = setBasic
	for s := d.writingScreen(); style >= 18 && d.column < int(style-16)/2*4; {
		d.write(s, ' ')
	}
}

// writePair writes one or two characters.
//
// Parameters:
//   - high: the first character, or the table of the second character.
//   - low: the second character, or zero.
func (d *analogDecoder) writePair(high, low byte) {
	s := d.writingScreen()
	s.used |= 1 << d.row
	switch high {
	case 0x11:
		d.cursor.set = setSpecial
	case 0x12, 0x13:
		// The character before this one is similar, for old decoders that do not have this table.
		d.column = max(d.column-1, 0)
		d.cursor.set = setSpanish + characterSet(high-0x12)
	default:
		d.cursor.set = setBasic
		d.write(s, high)
	}
	if low != 0 {
		d.write(s, low)
	}
	d.write(s, 0)
	d.touched = d.touched || d.mode != popOn
}

// control does a command that changes the mode or the screen.
//
// Parameters:
//   - code: the command.
func (d *analogDecoder) control(code byte) {
	switch code {
	case 0x20:
		d.mode = popOn
	case 0x24: // Remove the end of the row.
		d.write(d.writingScreen(), 0)
	case 0x25, 0x26, 0x27:
		d.mode, d.rollRows = rollUp, int(code-0x23)
	case 0x29:
		d.mode = paintOn
	case 0x2B:
		d.mode = textMode
	case 0x2C:
		d.eraseVisible()
	case 0x2D:
		if !d.realTime {
			d.capture()
		}
		d.roll()
		d.column = 0
	case 0x2E:
		if d.realTime { // The usual mode has the last text on this screen.
			d.screens[1-d.active].used = 0
		}
	case 0x2F:
		d.active = 1 - d.active
		if !d.realTime {
			d.eraseVisible()
		}
		d.column = 0
		if d.realTime {
			d.capture()
		}
	}
}

// eraseVisible removes the text from the screen. In the usual mode, it first gets the text for the subtitle.
func (d *analogDecoder) eraseVisible() {
	if !d.realTime {
		d.capture()
	}
	d.screens[d.active].used, d.cursor.background = 0, captionBlack
	if d.realTime {
		d.capture()
	}
}

// roll moves the last lines up by one row, and removes the other lines.
func (d *analogDecoder) roll() {
	if d.mode == textMode {
		return
	}
	s := d.writingScreen()
	first := d.row + 1 - min(d.row+1, d.rollRows)
	s.used &= (1<<(d.row+1) - 1) &^ (1<<first - 1)
	for row := first; row <= d.row && s.used != 0; row++ {
		s.rows[row] = s.rows[row+1]
		s.used |= s.used >> 1 & (1 << row)
	}
	s.used &^= 1 << d.row
}

// capture writes the text of the visible screen to the buffer.
func (d *analogDecoder) capture() {
	s := &d.screens[d.active]
	margin := 0 // The number of spaces that are at the start of all rows.
	for i := range s.rows {
		if s.used>>i&1 != 0 {
			if n := leadingSpaces(&s.rows[i]); margin == 0 || n < margin {
				margin = n
			}
		}
	}
	var lines []string
	previous := analogCell{background: captionBlack}
	for i := range s.rows {
		if s.used>>i&1 != 0 {
			var line string
			line, previous = lineText(&s.rows[i], i, margin, previous)
			lines = append(lines, line)
		}
	}
	d.buffers[d.bufferIndex], d.changed = strings.Join(lines, lineBreak), true
}

// leadingSpaces returns the number of spaces at the start of a row.
//
// Parameters:
//   - row: the row.
func leadingSpaces(row *[analogColumns + 1]analogCell) (count int) {
	for row[count].code == ' ' && row[count].set == setBasic {
		count++
	}
	return count
}

// lineText returns the text of a row with ASS markup.
//
// Parameters:
//   - cells: the row.
//   - row: its number.
//   - margin: the number of spaces to ignore.
//   - previous: the cell before the row, which has the properties that apply at its start.
//
// The second result is the last cell.
func lineText(cells *[analogColumns + 1]analogCell, row, margin int, previous analogCell) (string, analogCell) {
	const left, top, columnWidth, rowHeight = 0.1, 0.1, 0.0250, 0.0533 // Parts of the screen.
	start := min(leadingSpaces(cells), margin)
	x := int(ass.DefaultWidth * (left + float64(columnWidth*float64(start))))
	y := int(ass.DefaultHeight * (top + float64(rowHeight*float64(row))))
	var b strings.Builder
	fmt.Fprintf(&b, `{\an7}{\pos(%d,%d)}`, x, y)
	hasText := false
	for _, c := range cells[start:] {
		if c.code == 0 {
			break
		}
		if c.font != previous.font {
			b.WriteString(endMarkup[previous.font] + startMarkup[c.font])
		}
		if c.color != previous.color {
			b.WriteString(`{\c&H` + colorCodes[c.color] + `&}`)
		}
		if c.background != previous.background {
			b.WriteString(`{\3c&H` + colorCodes[c.background] + `&}`)
		}
		previous = c
		character, isSpecial := characterTables[c.set][c.code]
		switch {
		case isSpecial:
			b.WriteRune(character)
		case c.code == ' ' && !hasText:
			b.WriteString(`\h`) // A usual space at the start of a line is not visible.
			continue
		default:
			b.WriteByte(c.code)
		}
		hasText = true
	}
	return b.String(), previous
}
