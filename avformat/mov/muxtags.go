// Metadata of MP4 files for the output
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/movenc.c in FFmpeg 9.1.

package mov

import (
	"cmp"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// tagName connects the name of a box with a name in the metadata.
type tagName struct{ box, key string }

// These lists give the boxes in the order of the file.
var (
	mobileTexts = []tagName{
		{"perf", "artist"}, {"titl", "title"}, {"auth", "author"}, {"gnre", "genre"}, {"dscp", "comment"}, {"albm", "album"},
		{"cprt", "copyright"}, {"yrrc", "date"},
	}
	quickTimeTexts = []tagName{
		{"\xa9ART", "artist"}, {"\xa9nam", "title"}, {"\xa9aut", "author"}, {"\xa9alb", "album"}, {"\xa9day", "date"},
		{"\xa9swr", "encoder"}, {"\xa9des", "comment"}, {"\xa9cmt", "comment"}, {"\xa9gen", "genre"},
		{"\xa9cpy", "copyright"}, {"\xa9mak", "make"}, {"\xa9mod", "model"}, {"\xa9xyz", "location"},
		{"\xa9key", "keywords"},
	}
	itemTexts = []tagName{
		{"\xa9nam", "title"}, {"\xa9ART", "artist"}, {"aART", "album_artist"}, {"\xa9wrt", "composer"}, {"\xa9alb", "album"},
		{"\xa9day", "date"}, {"\xa9too", "encoding_tool"}, {"\xa9cmt", "comment"}, {"\xa9gen", "genre"}, {"cprt", "copyright"},
		{"\xa9grp", "grouping"}, {"\xa9lyr", "lyrics"}, {"desc", "description"}, {"ldes", "synopsis"}, {"tvsh", "show"},
		{"tven", "episode_id"}, {"tvnn", "network"}, {"keyw", "keywords"},
	}
	itemNumbers = []tagName{ // The first two numbers have 4 bytes, and the others have one byte.
		{"tves", "episode_sort"}, {"tvsn", "season_number"}, {"stik", "media_type"}, {"hdvd", "hd_video"},
		{"pgap", "gapless_playback"}, {"cpil", "compilation"},
	}
)

// These are the types of a value in the metadata.
const (
	valueText    = 1
	valueInteger = 0x15
)

// leadingNumber returns the integer at the start of a text, or zero.
//
// Parameters:
//   - text: the text.
func leadingNumber(text string) int {
	text = strings.TrimLeft(text, " \t\n\v\f\r")
	end := 0
	for end < len(text) && (text[end] >= '0' && text[end] <= '9' || end == 0 && (text[0] == '-' || text[0] == '+')) {
		end++
	}
	number, _ := strconv.Atoi(text[:end])
	return number
}

// metadata returns a text from the metadata of the file, and the code of its language. The code is zero if the metadata do
// not give the language. For this, the metadata have the same text with a name such as "title-eng".
//
// Parameters:
//   - key: the name of the text.
func (m *muxer) metadata(key string) (text string, language uint16) {
	text, found := m.out.Metadata.Get(key)
	if !found {
		return "", 0
	}
	for other, value := range m.out.Metadata.All() {
		if len(other) == len(key)+4 && other[len(key)] == '-' && strings.EqualFold(other[:len(key)], key) && value == text {
			if code, ok := isom.LanguageCode(other[len(key)+1:], true); ok {
				return text, code
			}
		}
	}
	return text, 0
}

// dataBox writes a value in the format of iTunes.
//
// Parameters:
//   - kind: the type of the value.
//   - value: the value.
func (b *boxes) dataBox(kind uint32, value []byte) {
	b.box("data", func() {
		b.numbers(kind, 0)
		b.bytes(value)
	})
}

// nonEmptyBox writes a box if it has contents.
//
// Parameters:
//   - name: the name of the box.
//   - contents: the function adds the contents.
func (b *boxes) nonEmptyBox(name string, contents func()) {
	start := len(*b)
	b.box(name, contents)
	if len(*b) == start+8 {
		*b = (*b)[:start]
	}
}

// userData writes the box with the metadata of the file.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (m *muxer) userData(b *boxes) {
	b.nonEmptyBox("udta", func() {
		switch {
		case m.mode&mode3GP != 0:
			for _, tag := range mobileTexts {
				m.mobileText(b, tag)
			}
			m.locationBox(b)
		case m.mode == modeMOV && !m.has(keyedMetadata):
			for _, tag := range quickTimeTexts {
				if text, language := m.metadata(tag.key); text != "" {
					if language == 0 {
						language, _ = isom.LanguageCode("und", true)
					}
					b.box(tag.box, func() {
						b.halves(uint16(len(text)), language)
						b.text(text)
					})
				}
			}
			if text, _ := m.metadata("xmp"); text != "" {
				b.box("XMP_", func() { b.text(text) })
			}
		default:
			m.metadataBox(b)
			m.locationBox(b)
		}
		if len(m.out.Chapters) > 0 && !m.has(omitChapters) {
			m.chapterBox(b)
		}
	})
}

// metadataBox writes the metadata in the format of iTunes, or with the names of the metadata.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (m *muxer) metadataBox(b *boxes) {
	b.fullBox("meta", 0, 0, func() {
		if !m.has(keyedMetadata) {
			b.fullBox("hdlr", 0, 0, func() {
				b.u32(0)
				b.text("mdirappl")
				b.zeros(9)
			})
			b.box("ilst", func() { m.itemList(b) })
			return
		}
		b.fullBox("hdlr", 0, 0, func() {
			b.u32(0)
			b.text("mdta")
			b.zeros(13)
		})
		b.fullBox("keys", 0, 0, func() {
			b.u32(uint32(m.out.Metadata.Len()))
			for key := range m.out.Metadata.All() {
				b.box("mdta", func() { b.text(key) })
			}
		})
		b.box("ilst", func() {
			number := uint32(1)
			for _, value := range m.out.Metadata.All() {
				start := len(*b)
				b.box("    ", func() { b.dataBox(valueText, []byte(value)) })
				b.replace(start+4, number) // The number of the key replaces the name of the box.
				number++
			}
		})
	})
}

// itemList writes the metadata in the format of iTunes.
//
// Parameters:
//   - b: the function adds the boxes to this buffer.
func (m *muxer) itemList(b *boxes) {
	for _, tag := range itemTexts {
		text, _ := m.metadata(tag.key)
		if text == "" && tag.key == "encoding_tool" && !m.out.BitExact {
			text = m.out.Vendor()
		}
		if text != "" {
			b.box(tag.box, func() { b.dataBox(valueText, []byte(text)) })
		}
	}
	for i, tag := range itemNumbers {
		if text, ok := m.out.Metadata.Get(tag.key); ok {
			value := []byte{0, 0, 0, byte(leadingNumber(text))}
			if i >= 2 {
				value = value[3:]
			}
			b.box(tag.box, func() { b.dataBox(valueInteger, value) })
		}
	}
	b.nonEmptyBox("covr", func() {
		for _, t := range m.tracks[:m.streams] {
			if t.cover != nil && len(t.cover.Data) > 0 {
				b.dataBox(t.tag, t.cover.Data)
			}
		}
	})
	for _, tag := range []tagName{{"trkn", "track"}, {"disk", "disc"}} {
		text, _ := m.out.Metadata.Get(tag.key)
		if number := leadingNumber(text); number != 0 {
			_, total, _ := strings.Cut(text, "/")
			b.box(tag.box, func() {
				var value boxes
				value.halves(0, uint16(number), uint16(leadingNumber(total)), 0)
				b.dataBox(0, value)
			})
		}
	}
	if text, _ := m.out.Metadata.Get("tmpo"); leadingNumber(text) != 0 {
		tempo := leadingNumber(text)
		b.box("tmpo", func() { b.dataBox(valueInteger, []byte{byte(tempo >> 8), byte(tempo)}) })
	}
	if text, _ := m.out.Metadata.Get("disc_subtitle"); text != "" {
		b.box("----", func() {
			b.fullBox("mean", 0, 0, func() { b.text("com.apple.iTunes") })
			b.fullBox("name", 0, 0, func() { b.text("DISCSUBTITLE") })
			b.dataBox(valueText, []byte(text))
		})
	}
}

// mobileText writes a text of the metadata in the format of 3GP.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - tag: the names.
func (m *muxer) mobileText(b *boxes, tag tagName) {
	text, _ := m.out.Metadata.Get(tag.key)
	if !isText(text) {
		return
	}
	b.fullBox(tag.box, 0, 0, func() {
		if tag.box == "yrrc" {
			b.u16(uint16(leadingNumber(text)))
			return
		}
		language, _ := isom.LanguageCode("eng", true)
		b.u16(language)
		b.textZ(text)
		if tag.box == "albm" {
			if track, ok := m.out.Metadata.Get("track"); ok {
				b.byte(byte(leadingNumber(track)))
			}
		}
	})
}

// cutNumber divides a text into the number at its start and the rest. The number has a sign, digits and a fraction.
//
// Parameters:
//   - text: the text.
func cutNumber(text string) (number float64, rest string, found bool) {
	end, dots := 0, 0
	for end < len(text) && (text[end] >= '0' && text[end] <= '9' || text[end] == '.' && dots == 0 ||
		end == 0 && (text[0] == '-' || text[0] == '+')) {
		if text[end] == '.' {
			dots++
		}
		end++
	}
	number, err := strconv.ParseFloat(text[:end], 64)
	return number, text[end:], err == nil
}

// locationBox writes the place of the recording. The metadata has it in the form of ISO 6709, such as "+27.5916+086.5640/".
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (m *muxer) locationBox(b *boxes) {
	text, language := m.metadata("location")
	if _, found := m.out.Metadata.Get("location"); !found {
		return
	}
	latitude, rest, correct := cutNumber(text)
	longitude, rest, isPair := cutNumber(rest)
	if !correct || !isPair {
		m.warn("malformed location metadata")
		return
	}
	altitude, rest, _ := cutNumber(rest)
	place := strings.TrimPrefix(rest, "/")
	if place == rest {
		place = ""
	}
	fixed := func(v float64) uint32 {
		return uint32(int32(max(min(v*(1<<16), math.MaxInt32), math.MinInt32)))
	}
	b.fullBox("loci", 0, 0, func() {
		b.u16(language)
		b.textZ(place)
		b.byte(0) // The place is the location of the recording.
		b.numbers(fixed(longitude), fixed(latitude), fixed(altitude))
		b.textZ("earth")
		b.byte(0) // There are no notes.
	})
}

// chapterBox writes the names and the times of the chapters in the format of Nero.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (m *muxer) chapterBox(b *boxes) {
	unit := avutil.Rational{Num: 1, Den: 10000000}
	chapters := m.out.Chapters[:min(len(m.out.Chapters), math.MaxUint8)]
	b.fullBox("chpl", 1, 0, func() {
		b.u32(0)
		b.byte(byte(len(chapters)))
		for _, c := range chapters {
			title, _ := c.Metadata.Get("title")
			title = title[:min(len(title), math.MaxUint8)]
			b.u64(uint64(avutil.RescaleTime(c.Start, c.TimeBase, unit)))
			b.byte(byte(len(title)))
			b.text(title)
		}
	})
}

// trackMetadata writes the title and the purpose of a track.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - s: the stream, or nil.
func (m *muxer) trackMetadata(b *boxes, s *avformat.Stream) {
	if s == nil {
		return
	}
	b.nonEmptyBox("udta", func() {
		if title, _ := s.Metadata.Get("title"); m.mode&(modeMP4|modeMOV) != 0 && isText(title) {
			b.box("name", func() { b.text(title) })
		}
		if m.mode != modeMP4 {
			return
		}
		for _, role := range isom.Roles {
			if s.Disposition&role.Disposition != 0 {
				b.fullBox("kind", 0, 0, func() {
					b.textZ(isom.RoleScheme)
					b.textZ(role.Name)
				})
			}
		}
	})
}

// portableTitle writes the title of the file in the format of the PlayStation Portable.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (m *muxer) portableTitle(b *boxes) {
	title, found := m.out.Metadata.Get("title")
	if !found {
		return
	}
	// text writes one text with 16 bits for each character.
	text := func(kind uint32, language, text string) {
		if !isText(cmp.Or(text, " ")) {
			return
		}
		runes := []rune(text)
		code, _ := isom.LanguageCode(language, true)
		b.u16(uint16(2*(len(runes)+1) + 10))
		b.u32(kind)
		b.halves(code, 1)
		for _, r := range append(runes, 0) {
			b.u16(uint16(r))
		}
	}
	b.box("uuid", func() {
		b.text("USMT")
		b.numbers(0x21D24FCE, 0xBB88695C, 0xFAC9C740)
		b.box("MTDT", func() {
			language, _ := isom.LanguageCode("und", true)
			b.halves(4, 12, 0, 11, language, 0, 0x021C)
			if !m.out.BitExact {
				text(4, "eng", m.out.Vendor())
			}
			text(1, "eng", title)
			text(3, "und", "2006/04/01 11:11:11")
		})
	})
}
