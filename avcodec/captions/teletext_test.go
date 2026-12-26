// Tests for the teletext decoder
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

package captions

import (
	"math/bits"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

// teletextRow returns a unit with one row.
//
// Parameters:
//   - magazine, row: the address of the row.
//   - start: numbers of 4 bits before the text.
//   - text: the text. The function adds spaces to fill the row.
func teletextRow(magazine, row int, start []int, text string) []byte {
	unit := []byte{3, unitSize, 0, 0xE4}
	address := magazine&7 | row<<3
	for _, value := range append([]int{address & 15, address >> 4}, start...) {
		for code, number := range hamming {
			// The correct code is the center of the codes that the decoder accepts.
			if int(number) == value && hamming[code^1] == number && hamming[code^2] == number {
				unit = append(unit, bits.Reverse8(byte(code)))
				break
			}
		}
	}
	for len(unit) < unitSize+2 {
		c := byte(' ')
		if len(text) > 0 {
			c, text = text[0], text[1:]
		}
		if bits.OnesCount8(c)%2 == 0 {
			c |= 0x80
		}
		unit = append(unit, bits.Reverse8(c))
	}
	return unit
}

// teletextHeader returns a unit with the header of a page.
//
// Parameters:
//   - page: the number of the page with 4 bits for each digit.
//   - flags: the flags.
func teletextHeader(page, flags int) []byte {
	start := []int{page & 15, page >> 4 & 15}
	for i := range headerLength - 2 {
		start = append(start, flags>>(4*i)&15)
	}
	return teletextRow(page>>8, 0, start, "")
}

// teletextPacket joins units to a packet.
//
// Parameters:
//   - at: the time in milliseconds.
//   - units: the units.
func teletextPacket(at int64, units ...[]byte) *avcodec.Packet {
	data := []byte{0x10}
	for _, unit := range units {
		data = append(data, unit...)
	}
	return &avcodec.Packet{Data: data, PTS: at, TimeBase: testBase}
}

// subtitleHeader contains the flags of the pages in the tests.
const subtitleHeader = flagErase | flagSubtitle | flagSuppressHeader

// teletextProgram returns a program with subtitles on two pages, and with a page that has no subtitles.
func teletextProgram() []*avcodec.Packet {
	german := 4 << languageShift
	damaged := teletextRow(0, 20, nil, "\x0B\x0BZwei\x0A\x0A")
	damaged[4] ^= 1 // The decoder can correct one bit.
	return []*avcodec.Packet{
		teletextPacket(0, teletextHeader(0x100, flagErase), teletextRow(1, 5, nil, "News")),
		teletextPacket(1000, teletextHeader(0x088, subtitleHeader|german), teletextRow(0, 20, nil, "x \x0D\x0B\x0B{bung} \x03gelb\x0A\x0A")),
		teletextPacket(1040, teletextRow(0, 22, nil, "\x0B\x0B  a  b\x0A\x0A")),
		teletextPacket(1080, teletextHeader(0x100, flagErase), teletextRow(1, 5, nil, "News")),
		teletextPacket(2000, teletextHeader(0x189, subtitleHeader), teletextRow(1, 3, nil, "\x0B\x0B{Two}")),
		teletextPacket(3000, teletextHeader(0x088, subtitleHeader|german), damaged),
		teletextPacket(4000, teletextHeader(0x088, subtitleHeader|german)),
		teletextPacket(5000, teletextHeader(0x088, subtitleHeader|german)),
	}
}

// TestTeletext examines the selection of pages, the characters and the times.
func TestTeletext(t *testing.T) {
	first := []string{`1000+2000 äbungü  {\1c&H00FFFF&}gelb{\1c&HFFFFFF&}\Na  b`, `3000+1000 Zwei`}
	second := []string{`2000+3000 {\an8}¼Two¾`}
	stream := &avcodec.Parameters{ID: avcodec.DVBTeletext}
	check(t, decodeStream(t, stream, nil, teletextProgram()...), first...)
	check(t, decodeStream(t, stream, []string{"page", "888"}, teletextProgram()...), first...) // The number of this page is 0x088 in the program.
	check(t, decodeStream(t, stream, []string{"page", "189"}, teletextProgram()...), second...)
	stream.Extradata = []byte{typeSubtitle<<3 | 1, 0x89}
	check(t, decodeStream(t, stream, nil, teletextProgram()...), second...)
	check(t, decodeStream(t, stream, []string{"language", "polish"}, teletextProgram()...), `2000+3000 {\an8}żTwoł`)
}

// FuzzTeletext gives damaged packets to the decoder.
func FuzzTeletext(f *testing.F) {
	for _, p := range teletextProgram() {
		f.Add(p.Data)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		stream := &avcodec.Parameters{ID: avcodec.DVBTeletext}
		decodeStream(t, stream, nil, &avcodec.Packet{Data: data, TimeBase: testBase}, &avcodec.Packet{Data: data, TimeBase: testBase})
	})
}

// BenchmarkTeletext measures the decoder.
func BenchmarkTeletext(b *testing.B) {
	packets, size := teletextProgram(), 0
	for _, p := range packets {
		size += len(p.Data)
	}
	b.SetBytes(int64(size))
	b.ReportAllocs()
	for b.Loop() {
		decodeStream(b, &avcodec.Parameters{ID: avcodec.DVBTeletext}, nil, packets...)
	}
}
