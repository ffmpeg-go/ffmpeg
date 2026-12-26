// Decoder for teletext subtitles
// Copyright (c) 2007 Vincent Penne
// Some code comes from the DVB decoder of ProjectX, (c) 2001-2005 by dvb.matt.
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

// Ported to Go from modules/codec/telx.c in VLC 4.0 (development version).

package captions

import (
	"fmt"
	"math/bits"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the options of the decoder.
const (
	optionPage     = "page"     // The number of the page, from 100 to 899. Zero selects the first page with subtitles.
	optionLanguage = "language" // The language that selects the national characters. The usual source is the page itself.
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "teletext", LongName: "Teletext subtitles", ID: avcodec.DVBTeletext, Type: avcodec.Subtitle,
			Options: []string{optionPage, optionLanguage, ass.BitExact},
		},
		New: newTeletextDecoder,
	})
}

// These are the values in a teletext packet.
const (
	unitTeletext  = 2 // The type of a unit with teletext. The next type is for subtitles.
	unitSize      = 44
	rowBytes      = 4 // The position of the text in a unit.
	rowLength     = 40
	pageRows      = 24 // The number of rows on a page. Row 0 is the header.
	headerLength  = 8
	noPage        = -1
	middleRow     = pageRows / 2
	typeSubtitle  = 2 // The types of the pages in the description of a program.
	typeImpaired  = 5
	characterMask = 0x7F
)

// These are the bits in the header of a page. The first half byte is in the lowest bits.
const (
	flagErase          = 1 << 7
	flagSubtitle       = 1 << 15
	flagSuppressHeader = 1 << 16
	flagSerial         = 1 << 20 // All pages come one after the other. If not, each of 8 magazines sends its pages independently.
	languageShift      = 21
)

// teletextDecoder makes subtitles from one page of teletext.
type teletextDecoder struct {
	ass.Format
	timeline
	page     int  // The magazine in the high bits, and two decimal digits of 4 bits. It is noPage if it is not known yet.
	selected bool // The user or the program selected the page. It is thus not necessary that the page has the flag for subtitles.
	language int  // The index in nationalCharacters, or a negative number.

	open       bool // The rows that come next belong to the page.
	pageStart  time.Duration
	characters *[13]rune
	rows       [pageRows]string
}

// newTeletextDecoder makes a decoder for teletext.
//
// Parameters:
//   - stream: the format of the stream. Its extra data can contain the numbers of the pages.
//   - options: the options of the decoder.
func newTeletextDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	d := &teletextDecoder{
		Format: ass.Format{Stream: *stream}, page: noPage,
		language: options.NamedInt(optionLanguage, noPage, noPage, len(nationalCharacters)-1, languages),
	}
	d.Stream.SubtitleHeader = ass.NewHeader().Text(options.Bool(ass.BitExact, false))
	if number := options.Int(optionPage, 0, 0, 899); number >= 100 {
		d.page, d.selected = number/100%8<<8|number/10%10<<4|number%10, true
	} else if number != 0 {
		return nil, fmt.Errorf("the teletext page %d: %w", number, avutil.ErrInvalidData)
	}
	for entry := stream.Extradata; len(entry) >= 2 && d.page == noPage; entry = entry[2:] {
		if kind := entry[0] >> 3; kind == typeSubtitle || kind == typeImpaired {
			d.page, d.selected = int(entry[0]&7)<<8|int(entry[1]), true
		}
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *teletextDecoder) Decode(p *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if p == nil {
		d.closePage()
		d.finish()
		return d.deliver(emit)
	}
	now := d.timeOf(p)
	d.lastEnd = now
	if len(p.Data) > 0 && p.Data[0]>>4 == 1 { // The first byte is the type of the data.
		for data := p.Data[1:]; len(data) >= 2; {
			size := int(data[1])
			if size > len(data)-2 {
				break
			}
			if data[0]&^1 == unitTeletext && size == unitSize {
				d.readRow(now, data[2:][:size])
			}
			data = data[2+size:]
		}
	}
	return d.deliver(emit)
}

// readRow reads one row of a page.
//
// Parameters:
//   - now: the time of the packet.
//   - unit: the data of the unit. It starts with the number of the video line and a constant byte.
func (d *teletextDecoder) readRow(now time.Duration, unit []byte) {
	address, ok := readHamming(unit[2:4])
	if !ok {
		return
	}
	magazine, row := address&7, address>>3
	switch {
	case row == 0:
		d.readHeader(now, magazine, unit[rowBytes:])
	case d.open && magazine == d.page>>8 && row < pageRows:
		d.rows[row] = d.readText(unit[rowBytes:][:rowLength])
	}
}

// readHeader reads the first row of a page. This row ends the page before it.
//
// Parameters:
//   - now: the time of the packet.
//   - magazine: the number of the magazine. It is zero for the pages from 800.
//   - data: the row.
func (d *teletextDecoder) readHeader(now time.Duration, magazine int, data []byte) {
	number, isNumber := readHamming(data[:2])
	flags, ok := readHamming(data[2:headerLength])
	if !isNumber || !ok {
		return
	}
	if magazine == d.page>>8 || flags&flagSerial != 0 {
		d.closePage()
	}
	const subtitleFlags = flagSubtitle | flagSuppressHeader
	page := magazine<<8 | number
	if d.page == noPage && flags&subtitleFlags == subtitleFlags {
		d.page = page
	}
	if page != d.page {
		return
	}
	if !d.selected && flags&flagSubtitle == 0 {
		return
	}
	d.open, d.pageStart = true, now
	language := d.language
	if language < 0 {
		language = flags >> languageShift & 7
	}
	d.characters = &nationalCharacters[language]
	if flags&flagErase != 0 {
		d.rows = [pageRows]string{}
	}
}

// closePage shows the page after its last row.
func (d *teletextDecoder) closePage() {
	if !d.open {
		return
	}
	d.open = false
	var lines []string
	last := 0
	for row, text := range d.rows {
		if text != "" {
			lines, last = append(lines, text), row
		}
	}
	if len(lines) == 0 {
		d.replace(nil, d.pageStart)
		return
	}
	text := strings.Join(lines, lineBreak)
	if last < middleRow {
		text = `{\an8}` + text // The text is at the top of the screen.
	}
	d.replace([]string{text}, d.pageStart)
}

// readHamming reads a number from bytes with 4 bits of data and 4 bits for the correction of errors. The first byte contains the
// lowest bits. The second result is false if there are too many errors.
//
// Parameters:
//   - data: the bytes.
func readHamming(data []byte) (value int, ok bool) {
	for i, b := range data {
		half := hamming[bits.Reverse8(b)]
		if half < 0 {
			return 0, false
		}
		value |= int(half) << (4 * i)
	}
	return value, true
}

// hamming contains the number for each byte, or a negative number if two bits or more are incorrect.
var hamming = func() (table [256]int8) {
	codes := [16]byte{0x15, 0x02, 0x49, 0x5E, 0x64, 0x73, 0x38, 0x2F, 0xD0, 0xC7, 0x8C, 0x9B, 0xA1, 0xB6, 0xFD, 0xEA}
	for b := range table {
		table[b] = -1
		for value, code := range codes {
			if bits.OnesCount8(byte(b)^code) <= 1 {
				table[b] = int8(value)
			}
		}
	}
	return table
}()

// These are the control codes in a row. Each of them uses the space of one character.
const (
	codeLastColor     = 7 // The codes from 0 to 7 select the color of the text.
	codeEndBox        = 0x0A
	codeStartBox      = 0x0B // The text outside a box is not visible above the video image.
	codeFirstGraphics = 0x10
	codeLastGraphics  = 0x17 // The codes from 0x10 to 0x17 select the color of blocks. The characters then are not letters.
)

// teletextWhite is the color at the start of a row.
const teletextWhite = 7

// readText converts a row to the text of an event, without the spaces at the start and at the end.
//
// Parameters:
//   - data: the characters.
func (d *teletextDecoder) readText(data []byte) string {
	var b strings.Builder
	color, shown, spaces, isGraphic := teletextWhite, teletextWhite, 0, false
row:
	for _, raw := range data {
		c := bits.Reverse8(raw) & characterMask
		if bits.OnesCount8(raw)%2 == 0 {
			c = ' ' // The number of bits must be odd.
		}
		if c <= ' ' || isGraphic && c&0x20 != 0 {
			switch {
			case c == codeStartBox:
				b.Reset() // Some programs have text that is not visible before the box.
				shown = teletextWhite
			case c == codeEndBox && b.Len() > 0:
				break row
			case c >= 1 && c <= codeLastColor:
				color, isGraphic = int(c), false
			case c >= codeFirstGraphics && c <= codeLastGraphics:
				isGraphic = true
			}
			spaces++
			continue
		}
		if b.Len() > 0 {
			b.WriteString(strings.Repeat(" ", spaces))
		}
		spaces = 0
		if color != shown {
			// Each bit of the number is one of the basic colors: red, green and blue.
			fmt.Fprintf(&b, `{\1c&H%02X%02X%02X&}`, 255*(color>>2), 255*(color>>1&1), 255*(color&1))
			shown = color
		}
		b.WriteString(ass.Escape(string(d.character(c)), "", false))
	}
	if shown != teletextWhite {
		b.WriteString(`{\1c&HFFFFFF&}`) // Each row starts with white text.
	}
	return b.String()
}

// nationalPositions contains the characters that are different in each language.
const nationalPositions = "#$@[\\]^_`{|}~"

// character returns the character for a code.
//
// Parameters:
//   - code: the code, from 0x21 to 0x7F.
func (d *teletextDecoder) character(code byte) rune {
	if i := strings.IndexByte(nationalPositions, code); i >= 0 {
		return d.characters[i]
	}
	if code == characterMask {
		return '■'
	}
	return rune(code)
}

// languages gives the index in nationalCharacters for each value of the option.
var languages = map[string]int{
	"auto": noPage, "english": 0, "french": 1, "swedish": 2, "czech": 3, "german": 4, "spanish": 5, "italian": 6, "romanian": 7,
	"lithuanian": 8, "polish": 9, "croatian": 10, "estonian": 11, "turkish": 12,
}

// nationalCharacters contains the characters at the positions of nationalPositions. A page can select only the first 8 rows.
var nationalCharacters = func() (table [13][13]rune) {
	for i, characters := range []string{
		"£$@←½→↑#―¼‖¾÷", "éïàëêùî#èâôûç", "#¤ÉÄÖÅÜ_éäöåü", "#ůčťžýířéáěúš", "#$§ÄÖÜ^_°äöüß", "ç$¡áéíóú¿üñèà", "£$é°ç→↑#ùàòèì",
		"#¤ŢÂŞĂÎıţâşăî", "#$ŠėęŽčūšąųžį", "#ńąŻŚŁćóężśłź", "#ËČĆŽĐŠëčćžđš", "#õŠÄÖŽÜÕšäöžü", "₺ğİŞÖÇÜĞışöçü",
	} {
		copy(table[i][:], []rune(characters))
	}
	return table
}()
