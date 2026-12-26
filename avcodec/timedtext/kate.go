// Kate decoder
// Copyright (C) 2000-2008 VLC authors and VideoLAN
// Copyright (C) 2008, 2009 Vincent Penquerc'h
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

// Ported to Go from modules/codec/kate.c in VLC 4.0 (development version), and from src/kate_decode.c and src/kate_fp.c in
// libkate 0.4.3. This is the notice of libkate:
//
// Copyright (C) 2008 Vincent Penquerc'h
//
// Redistribution and use in source and binary forms, with or without
// modification, are permitted provided that the following conditions
// are met:
//
// - Redistributions of source code must retain the above copyright
// notice, this list of conditions and the following disclaimer.
//
// - Redistributions in binary form must reproduce the above copyright
// notice, this list of conditions and the following disclaimer in the
// documentation and/or other materials provided with the distribution.
//
// - Neither the name of Vincent Penquerc'h nor the names of any
// contributor may be used to endorse or promote products derived from
// this software without specific prior written permission.
//
// THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
// ``AS IS'' AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
// LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
// A PARTICULAR PURPOSE ARE DISCLAIMED.  IN NO EVENT SHALL THE AUTHOR
// OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
// SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
// LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
// DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
// THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
// (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
// OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.

package timedtext

import (
	"fmt"
	"html"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avcodec/xiph"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	register("kate", "Kate", newKateReader)
}

// These are the types of the packets. The headers have different types, which the constant kateHeader is a part of.
const (
	kateHeader  = 0x80
	kateRegions = 0x82
	kateStyles  = 0x83
	kateText    = 0x00
	kateRepeat  = 0x02 // A copy of an earlier event, for a player that starts here.
)

// These are the sizes of the start of all headers, and of the first header.
const (
	kateStartSize  = 9
	kateHeaderSize = 64
)

// These are the versions of the format that added elements.
const (
	kateHasFont     = 2
	kateHasOffsets  = 4
	kateHasMetadata = 6
)

// kateUnit is the unit of a size.
type kateUnit uint32

const (
	katePixels kateUnit = iota
	katePercent
	kateMillionths
)

// kateRegion is an area on the screen for a text.
type kateRegion struct {
	unit                kateUnit
	x, y, width, height int32
	style               int32 // The number of the usual style for its texts. It is negative if there is none.
}

// kateStyle is a style of a text.
type kateStyle struct {
	horizontal, vertical     float64 // The position in the region, from -1 (left or top) to 1 (right or bottom).
	fontUnit, marginUnit     kateUnit
	fontHeight               float64
	left, top, right, bottom float64  // The distances from the text to the sides of the region.
	look                     ass.Look // The properties with the exception of the size.
	keepLines                bool     // Do not divide the lines that are too long.
}

// kateBits reads the elements of the headers and of the events.
type kateBits struct {
	bitio.LittleReader
	version uint32
}

// number reads a number. Small numbers have 4 bits.
func (b *kateBits) number() int32 {
	const isLong = 15
	v := int32(b.Bits(4))
	if v != isLong {
		return v
	}
	negative := b.Flag()
	size := int(b.Bits(5)) + 1
	if v = int32(b.Bits(size)); negative {
		v = -v
	}
	return v
}

// count reads the number of elements in a list. Each element has one bit or more, thus a larger number is not correct.
func (b *kateBits) count() (int, error) {
	n := int(b.number())
	if n < 0 || n > b.Left() {
		return 0, errKate
	}
	return n, nil
}

// errKate is the error for a damaged packet.
var errKate = fmt.Errorf("the Kate packet is not correct: %w", avutil.ErrInvalidData)

// check returns an error if the program read more bits than the packet has.
func (b *kateBits) check() error {
	if b.Left() < 0 {
		return errKate
	}
	return nil
}

// text reads bytes.
//
// Parameters:
//   - size: the number of bytes.
func (b *kateBits) text(size int) (string, error) {
	if size < 0 || size > b.Left()/8 {
		return "", errKate
	}
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(b.Bits(8))
	}
	return string(data), nil
}

// fractions reads numbers with 16 bits before the point and 16 bits after it. The numbers have the same number of zeros at
// the two ends, and the packet does not have these bits.
//
// Parameters:
//   - count: the number of numbers.
func (b *kateBits) fractions(count int) ([]float64, error) {
	if count == 0 {
		return nil, nil
	}
	head, tail := int(b.Bits(4)), int(b.Bits(4))
	size := 32 - head - tail
	if count > max(b.Left(), 0)/size {
		return nil, errKate
	}
	values := make([]float64, count)
	for i := range values {
		negative := head > 0 && b.Flag()
		v := int32(b.Bits(size) << tail)
		if negative {
			v = -v
		}
		values[i] = float64(v) / (1 << 16)
	}
	return values, nil
}

// skipUnknown ignores the elements that a newer version of the format adds.
func (b *kateBits) skipUnknown() error {
	for {
		size := int(b.number())
		if size < 0 || size > b.Left() {
			return errKate
		}
		if size == 0 {
			return b.check()
		}
		b.Skip(size)
	}
}

// skipMetadata ignores the metadata of an element, and the elements that a newer version adds.
func (b *kateBits) skipMetadata() error {
	if b.version < kateHasMetadata {
		return b.skipUnknown()
	}
	if b.number(); b.Flag() { // The number is the size of this part.
		count, err := b.count()
		if err != nil {
			return err
		}
		for range count {
			for range 2 { // The name and the value.
				if _, err := b.text(int(b.number())); err != nil {
					return err
				}
			}
			if err := b.skipUnknown(); err != nil {
				return err
			}
		}
		if err := b.skipUnknown(); err != nil {
			return err
		}
	}
	return b.skipUnknown()
}

// region reads a region.
func (b *kateBits) region() (r kateRegion, err error) {
	r.unit = kateUnit(b.Bits(8))
	for _, v := range []*int32{&r.x, &r.y, &r.width, &r.height, &r.style} {
		*v = b.number()
	}
	if b.version >= kateHasFont {
		b.number() // The size of this part.
		b.Flag()   // The player removes the parts of the text that are out of the region.
	}
	return r, b.skipMetadata()
}

// color reads a color.
func (b *kateBits) color() uint32 {
	red, green, blue, alpha := b.Bits(8), b.Bits(8), b.Bits(8), b.Bits(8)
	return ass.Color(uint8(red), uint8(green), uint8(blue), uint8(alpha))
}

// style reads a style.
func (b *kateBits) style() (s kateStyle, err error) {
	v, err := b.fractions(8)
	if err != nil {
		return s, err
	}
	s.horizontal, s.vertical, s.fontHeight = v[0], v[1], v[3]
	s.left, s.top, s.right, s.bottom = v[4], v[5], v[6], v[7]
	s.look = ass.NewLook()
	s.look.Color = b.color()
	b.Skip(2 * 32) // The colors of the background and of the lines.
	s.fontUnit, s.marginUnit = kateUnit(b.Bits(8)), kateUnit(b.Bits(8))
	s.look.Bold, s.look.Italic, s.look.Underline, s.look.Strikeout = b.Flag(), b.Flag(), b.Flag(), b.Flag()
	if b.version >= kateHasFont {
		b.number()
		b.Flag() // All lines of a paragraph have the same width.
		name, err := b.text(int(b.number()))
		if err != nil {
			return s, err
		}
		if name = fontName(name); name != "" {
			s.look.Font = name
		}
	}
	if b.version >= kateHasOffsets {
		b.number()
		s.keepLines = b.number() != 0
	}
	return s, b.skipMetadata()
}

// skipMotion ignores a motion, which moves the text or changes its properties during the event.
func (b *kateBits) skipMotion() error {
	count, err := b.count()
	if err != nil {
		return err
	}
	for range count {
		if b.Flag() {
			b.number() // The curve is in the headers.
			continue
		}
		b.Skip(8) // The type of the curve.
		points, err := b.count()
		if err != nil {
			return err
		}
		if err = b.skipUnknown(); err != nil {
			return err
		}
		lists, size := 2, points
		if points > 0 && b.Flag() {
			lists, size = 1, 2*points
		}
		for range lists {
			if _, err := b.fractions(size); err != nil {
				return err
			}
		}
	}
	if _, err := b.fractions(count); err != nil { // The durations.
		return err
	}
	b.Skip(3*8 + 1)
	return b.skipMetadata()
}

// kateReader reads Kate. A packet contains one text.
type kateReader struct {
	version       uint32
	width, height float64 // The size of the image in pixels.
	regions       []kateRegion
	styles        []kateStyle
	seen          map[int32]bool // The events with a number that the reader already returned.
}

// newKateReader makes the reader. Refer to [register].
func newKateReader(stream *avcodec.Parameters, _ *ass.Header) (reader, error) {
	headers, err := xiph.SplitLaced(stream.Extradata)
	if err != nil {
		return nil, err
	}
	first := headers[0]
	if len(first) < kateHeaderSize || first[0] != kateHeader || string(first[1:5]) != "kate" {
		return nil, fmt.Errorf("the first Kate header is not correct: %w", avutil.ErrInvalidData)
	}
	major, minor, encoding := first[9], first[10], first[12]
	if major > 0 || encoding != 0 {
		return nil, fmt.Errorf("version %d.%d of Kate with the text encoding %d: %w", major, minor, encoding, avutil.ErrUnsupported)
	}
	// VLC uses this size if it is not in the file.
	r := &kateReader{version: uint32(minor), width: 720, height: 576, seen: map[int32]bool{}}
	size := func(at int) float64 { return float64((int(first[at]>>4) | int(first[at+1])<<4) << (first[at] & 15)) }
	if width, height := size(16), size(18); width > 0 && height > 0 {
		r.width, r.height = width, height
	}
	for _, h := range headers[1:] {
		if len(h) < kateStartSize {
			continue
		}
		b := kateBits{bitio.NewLittleReader(h[kateStartSize:]), r.version}
		switch h[0] {
		case kateRegions:
			r.regions, err = readKateList(&b, b.region)
		case kateStyles:
			r.styles, err = readKateList(&b, b.style)
		}
		if err != nil {
			return nil, err
		}
	}
	return r, nil
}

// readKateList reads the elements in a header.
//
// Parameters:
//   - b: the header.
//   - read: reads one element.
func readKateList[T any](b *kateBits, read func() (T, error)) ([]T, error) {
	count, err := b.count()
	if err != nil {
		return nil, err
	}
	var list []T
	for range count {
		v, err := read()
		if err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	return list, nil
}

// kateEvent is a text with its properties.
type kateEvent struct {
	number    int32 // It is negative if the event has no number.
	text      string
	hasMarkup bool
	region    *kateRegion
	style     *kateStyle
}

// read implements [reader].
func (r *kateReader) read(p *avcodec.Packet) ([]screen, error) {
	if len(p.Data) == 0 || p.Data[0] != kateText && p.Data[0] != kateRepeat {
		return nil, nil
	}
	e, err := r.readEvent(kateBits{bitio.NewLittleReader(p.Data[1:]), r.version})
	if err != nil {
		return nil, err
	}
	if e.number >= 0 {
		if p.Data[0] == kateRepeat && r.seen[e.number] {
			return nil, nil
		}
		r.seen[e.number] = true
	}
	if content := e.markup(r); content != "" {
		return []screen{{texts: []string{content}}}, nil
	}
	return nil, nil
}

// readEvent reads an event. The demuxer already read the times.
//
// Parameters:
//   - b: the packet after its type.
func (r *kateReader) readEvent(b kateBits) (e kateEvent, err error) {
	b.Skip(3 * 64)
	if e.text, err = b.text(int(int32(b.Bits(32)))); err != nil {
		return e, err
	}
	if !utf8.ValidString(e.text) {
		return e, fmt.Errorf("the text is not UTF-8: %w", avutil.ErrInvalidData)
	}
	e.number = -1
	if b.Flag() {
		e.number = b.number()
	}
	if b.Flag() {
		count, err := b.count()
		if err != nil {
			return e, err
		}
		for range count {
			if b.Flag() {
				b.number()
			} else if err = b.skipMotion(); err != nil {
				return e, err
			}
		}
	}
	if b.Flag() {
		if err = r.readProperties(&b, &e); err != nil {
			return e, err
		}
	}
	if b.version >= kateHasFont {
		if b.number(); b.Flag() {
			err = readKateFormat(&b, &e)
		}
	}
	if e.style == nil && e.region != nil && e.region.style >= 0 && int(e.region.style) < len(r.styles) {
		e.style = &r.styles[e.region.style]
	}
	if err == nil {
		err = b.check()
	}
	return e, err
}

// readProperties reads the properties of an event that are different from the usual ones.
//
// Parameters:
//   - b: the packet.
//   - e: the event.
func (r *kateReader) readProperties(b *kateBits, e *kateEvent) (err error) {
	if b.Flag() && b.Bits(8) != 0 {
		return fmt.Errorf("the text encoding: %w", avutil.ErrUnsupported)
	}
	if b.Flag() {
		b.Skip(8) // The direction of the text.
	}
	if b.Flag() {
		if _, err = b.text(int(b.number())); err != nil { // The language.
			return err
		}
	}
	if e.region, err = readKateReference(b, r.regions, b.region); err != nil {
		return err
	}
	if e.style, err = readKateReference(b, r.styles, b.style); err != nil {
		return err
	}
	if _, err = readKateReference(b, r.styles, b.style); err != nil { // The style at the end of a motion.
		return err
	}
	if b.Flag() {
		b.number() // The images for the characters.
	}
	return nil
}

// readKateReference reads an element that is in a header or in the event. The result is nil if there is none.
//
// Parameters:
//   - b: the packet.
//   - list: the elements of the header.
//   - read: reads an element in the event.
func readKateReference[T any](b *kateBits, list []T, read func() (T, error)) (found *T, err error) {
	if b.Flag() {
		i := b.number()
		if i < 0 || int(i) >= len(list) {
			return nil, errKate
		}
		found = &list[i]
	}
	if b.Flag() {
		v, err := read()
		if err != nil {
			return nil, err
		}
		found = &v
	}
	return found, nil
}

// readKateFormat finds the type of the markup, which is after the images of the event.
//
// Parameters:
//   - b: the packet.
//   - e: the event.
func readKateFormat(b *kateBits, e *kateEvent) error {
	if b.Flag() {
		b.number() // The colors are in the headers.
	}
	if b.Flag() {
		b.Skip(32 * (int(b.Bits(8)) + 1))
		if err := b.skipMetadata(); err != nil {
			return err
		}
	}
	if b.Flag() {
		b.number() // The image is in the headers.
	}
	if b.Flag() {
		if known, err := b.skipImage(); err != nil || !known {
			return err
		}
	}
	e.hasMarkup = b.Flag() && b.Bits(8) != 0
	return b.check()
}

// skipImage ignores an image. The result is false if its size is not known. Then the elements after it are not known, too.
func (b *kateBits) skipImage() (known bool, err error) {
	width, height, depth := int(b.number()), int(b.number()), int(b.Bits(8))
	if width <= 0 || height <= 0 || depth > 8 {
		return false, errKate
	}
	size := width * height * depth
	if depth > 0 {
		b.number() // The colors.
	} else {
		const isPNG = 1
		if b.Bits(8) != isPNG {
			return false, nil // The image has a compression.
		}
		size = 8 * int(b.Bits(32))
	}
	if size < 0 || size > b.Left() {
		return false, errKate
	}
	if b.Skip(size); b.version >= kateHasOffsets {
		for range 3 { // The size of this part, and the position.
			b.number()
		}
	}
	return true, b.skipMetadata()
}

// markup returns the text of the event with ASS markup.
//
// Parameters:
//   - r: the reader.
func (e *kateEvent) markup(r *kateReader) string {
	look, l := ass.NewLook(), usualLayout
	if e.style != nil {
		look = e.style.look
		if height := e.style.fontHeight; height > 0 {
			look.Size = int(math.Round(min(max(fontSize(e.style.fontUnit.part(height, r.height)), 1), ass.DefaultHeight)))
		}
		l.horizontal, l.vertical = kateSide(e.style.horizontal), top-kateSide(e.style.vertical)
	}
	if e.region != nil {
		e.place(r, &l)
	}
	text := ass.NewText(ass.NewLook())
	if e.hasMarkup {
		addKateMarkup(text, e.text, look)
	} else {
		text.Add(strings.ReplaceAll(e.text, "\r", ""), look)
	}
	content := text.String()
	if content == "" {
		return ""
	}
	if e.style != nil && e.style.keepLines {
		content = `{\q2}` + content
	}
	return l.markup() + content
}

// kateSide returns the nearest of the three positions for a text: 0 for left or top, 1, or 2 for right or bottom.
//
// Parameters:
//   - position: the position, from -1 to 1.
func kateSide(position float64) int { return int(math.Round(min(max(position, -1), 1))) + 1 }

// part returns a size as a part of the image.
//
// Parameters:
//   - size: the size.
//   - total: the size of the image in pixels.
func (u kateUnit) part(size, total float64) float64 {
	switch u {
	case katePercent:
		return size / 100
	case kateMillionths:
		return size / 1e6
	}
	return size / total
}

// place sets the area for the text.
//
// Parameters:
//   - r: the reader.
//   - l: the layout.
func (e *kateEvent) place(r *kateReader, l *layout) {
	unit := e.region.unit
	l.x, l.width = unit.part(float64(e.region.x), r.width), unit.part(float64(e.region.width), r.width)
	l.y, l.height = unit.part(float64(e.region.y), r.height), unit.part(float64(e.region.height), r.height)
	l.hasPosition = true
	if s := e.style; s != nil {
		// The margins in pixels refer to the image. All others refer to the region.
		width, height := l.width, l.height
		if s.marginUnit == katePixels {
			width, height = 1, 1
		}
		left, top := float64(s.marginUnit.part(s.left, r.width)*width), float64(s.marginUnit.part(s.top, r.height)*height)
		l.x += left
		l.y += top
		l.width -= left + float64(s.marginUnit.part(s.right, r.width)*width)
		l.height -= top + float64(s.marginUnit.part(s.bottom, r.height)*height)
	}
}

// addKateMarkup adds a text with tags to an event. It ignores the tags that it does not know.
//
// Parameters:
//   - text: the text of the event.
//   - source: the text with tags.
//   - look: the look of the text without tags.
func addKateMarkup(text *ass.Text, source string, look ass.Look) {
	open := []ass.Look{look}
	for source != "" {
		plain, rest, _ := strings.Cut(source, "<")
		text.Add(strings.ReplaceAll(html.UnescapeString(plain), "\r", ""), open[len(open)-1])
		tag, after, _ := strings.Cut(rest, ">")
		source = after
		if strings.HasPrefix(tag, "/") {
			if len(open) > 1 {
				open = open[:len(open)-1]
			}
			continue
		}
		inner := open[len(open)-1]
		name, _, _ := strings.Cut(strings.TrimSpace(strings.TrimSuffix(tag, "/")), " ")
		switch strings.ToLower(name) {
		case "":
			continue
		case "br":
			text.NewLine()
			continue
		case "b":
			inner.Bold = true
		case "i":
			inner.Italic = true
		case "u":
			inner.Underline = true
		case "s":
			inner.Strikeout = true
		}
		if !strings.HasSuffix(tag, "/") {
			open = append(open, inner)
		}
	}
}
