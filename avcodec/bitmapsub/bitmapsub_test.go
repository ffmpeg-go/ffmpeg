// Tests for subtitles with images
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

package bitmapsub

import (
	"encoding/binary"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// timeBase is the time base of the test packets.
var timeBase = avutil.Rational{Num: 1, Den: 1000}

// decode returns the subtitles from packets. The first packet is at one second, and the other packets have no time.
//
// Parameters:
//   - t: the test.
//   - id: the codec.
//   - packets: the data of the packets.
func decode(t testing.TB, id avcodec.ID, packets ...string) (frames []*avutil.Frame, err error) {
	t.Helper()
	found, err := avcodec.FindDecoder(id)
	if err != nil {
		t.Fatal(err)
	}
	d, err := found.New(&avcodec.Parameters{ID: id}, avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	for i, data := range append(packets, "") {
		p := &avcodec.Packet{Data: []byte(data), PTS: avutil.NoTimestamp, TimeBase: timeBase}
		if i == 0 {
			p.PTS = 1000
		}
		if i == len(packets) {
			p = nil
		}
		if err := d.Decode(p, func(f *avutil.Frame) error {
			frames = append(frames, f)
			return nil
		}); err != nil {
			return frames, err
		}
	}
	return frames, nil
}

// check compares a subtitle with the correct values.
//
// Parameters:
//   - t: the test.
//   - frames, err: the results of the decoder.
//   - end: the correct duration in milliseconds.
//   - x, y: the correct position.
//   - rows: the correct pixels. The characters are the numbers of the pixels.
//   - palette: the correct colors.
func check(t *testing.T, frames []*avutil.Frame, err error, end uint32, x, y int, rows []string, palette ...uint32) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 || frames[0].PTS != 1000000 || frames[0].Subtitle.End != end {
		t.Fatalf("incorrect subtitles: %+v", frames)
	}
	r := frames[0].Subtitle.Regions[0]
	var got []string
	for row := range slices.Chunk(r.Pixels, r.Linesize) {
		var b strings.Builder
		for _, pixel := range row {
			b.WriteByte('0' + pixel)
		}
		got = append(got, b.String())
	}
	if r.X != x || r.Y != y || r.Width != len(rows[0]) || r.Height != len(rows) || !slices.Equal(got, rows) {
		t.Errorf("got the image %dx%d at %d, %d with\n%s", r.Width, r.Height, r.X, r.Y, strings.Join(got, "\n"))
	}
	if !slices.Equal(r.Palette, palette) {
		t.Errorf("got the colors %#x", r.Palette)
	}
}

// chaojiPackets returns a subtitle of a CVD in two packets.
func chaojiPackets() []string {
	image := "\x5E\x4D\x01" + // Row 0 has the runs 1, 222 and 0. Row 2 has the color 1 to its end.
		"\x02" // Row 1 has the color 2.
	description := "\x04\x02\xBF\x20" + "\x17\x00\x28\x14" + "\x1F\x00\x3C\x16" +
		"\x25\xEB\x80\x80" + "\x26\x10\x80\x80" + "\x37\x00\x8F\xF0"
	head := binary.BigEndian.AppendUint16(nil, uint16(len(image)+len(description)))
	head = binary.BigEndian.AppendUint16(head, uint16(4+len(image)))
	data := string(head) + image + description
	return []string{"\x00" + data[:11], "\x00" + data[11:]}
}

// superPackets returns a subtitle of an SVCD in two packets.
func superPackets() []string {
	data := "\x00\x00\x08\x00" + "\x00\x02\xBF\x20" + "\x00\x0A\x00\x14\x00\x05\x00\x03" +
		"\x10\x80\x80\x00" + "\xEB\x80\x80\xFF" + "\x10\x80\x80\x80" + "\x51\xF0\x5A\xFF" + "\x00" + "\x00\x04" +
		"\x60\xB0" + "\x04\x00" + // Row 0 has the pixels 12, 0 and 230. Row 2 has 0, 1 and 000.
		"\xFF\xC0" // Row 1 has the color 3.
	return []string{"\x70\x00\x00\x00\x01" + data[:20], "\x70\x00\x81\x00\x01" + data[20:]}
}

// cablePackets returns a subtitle of SCTE 27 in two sections.
func cablePackets() []string {
	image := "\x01" + "\xEE\x10" + // The text is white and has an outline.
		"\x00\xA0\x14\x00\xD0\x16" + "\x01" + "\x06\x10" + "\x00\x02" +
		"\xA1\x10" // Two pixels are on, two are off, and the remaining pixels are on.
	message := "eng\x80\x00\x00\x00\x00\x10\x1E" + string([]byte{0, byte(len(image))}) + image
	// section returns one part of the message.
	section := func(number byte, part string) string {
		body := "\x40\x00\x07\x00" + string([]byte{0x10, number}) + part + "\x00\x00\x00\x00"
		return "\xC6\x00" + string([]byte{byte(len(body))}) + body
	}
	return []string{section(0, message[:15]), section(1, message[15:])}
}

// TestDecoders examines the image, the colors and the times of each format.
func TestDecoders(t *testing.T) {
	frames, err := decode(t, "cvd_subtitle", chaojiPackets()...)
	check(t, frames, err, 2000, 10, 20, []string{"122201", "222222", "111111"}, 0, 0xFFFFFFFF, 0xFF000000, 0x88000000)
	frames, err = decode(t, "svcd_subtitle", superPackets()...)
	check(t, frames, err, 2000, 10, 20, []string{"12023", "33333", "01000"}, 0, 0xFFFFFFFF, 0x80000000, 0xFFFE0000)
	frames, err = decode(t, "scte_27", cablePackets()...)
	check(t, frames, err, 1001, 9, 19, []string{"02200", "21120", "02112", "00220"}, 0, 0xFFFCFCFC, 0xFF000000, 0)
}

// TestDamage examines subtitles without their first or second packet, and packets that are too short.
func TestDamage(t *testing.T) {
	for id, packets := range map[avcodec.ID][]string{
		"cvd_subtitle": chaojiPackets(), "svcd_subtitle": superPackets(), "scte_27": cablePackets(),
	} {
		for _, packet := range packets {
			if frames, err := decode(t, id, packet); len(frames) > 0 || err != nil {
				t.Errorf("%s: %d subtitles and the error %v from one packet", id, len(frames), err)
			}
		}
		if _, err := decode(t, id, packets[0][:3]); !errors.Is(err, avutil.ErrInvalidData) {
			t.Errorf("%s: the error %v from a short packet", id, err)
		}
	}
}

// FuzzDecoders gives damaged packets to all decoders.
func FuzzDecoders(f *testing.F) {
	for _, packets := range [][]string{chaojiPackets(), superPackets(), cablePackets()} {
		f.Add(packets[0], packets[1])
	}
	f.Fuzz(func(t *testing.T, first, second string) {
		for _, id := range []avcodec.ID{"cvd_subtitle", "svcd_subtitle", "scte_27"} {
			_, _ = decode(t, id, first, second)
		}
	})
}

// BenchmarkDecoders measures each decoder.
func BenchmarkDecoders(b *testing.B) {
	for id, packets := range map[avcodec.ID][]string{
		"cvd_subtitle": chaojiPackets(), "svcd_subtitle": superPackets(), "scte_27": cablePackets(),
	} {
		b.Run(string(id), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := decode(b, id, packets...); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
