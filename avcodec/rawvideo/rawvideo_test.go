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

package rawvideo

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// convert decodes a packet and encodes the frame again.
//
// Parameters:
//   - tb: the test.
//   - decoder: the decoder.
//   - data: the contents of the packet.
func convert(tb testing.TB, decoder avcodec.Decoder, data []byte) ([]byte, error) {
	encoder, err := newEncoder(decoder.Parameters(), avutil.NewOptions(nil))
	if err != nil {
		tb.Fatal(err)
	}
	var packet avcodec.Packet
	packet.Allocate(len(data))
	defer packet.Release()
	copy(packet.Data, data)
	var out []byte
	err = decoder.Decode(&packet, func(f *avutil.Frame) error {
		return encoder.Encode(f, func(p *avcodec.Packet) error { out = bytes.Clone(p.Data); return nil })
	})
	return out, err
}

// TestRoundTrip checks that the pixels of each format do not change.
func TestRoundTrip(t *testing.T) {
	for _, format := range avutil.PixelFormats() {
		width := 9
		if format == avutil.PixelFormatPAL8 {
			width = 12 // The decoder can take the bytes of a palette for padding, the same as FFmpeg.
		}
		size, err := avutil.ImageSize(format, width, 7)
		if err != nil {
			continue // A hardware format has no pixels in memory.
		}
		decoder, err := newDecoder(&avcodec.Parameters{PixelFormat: format, Width: width, Height: 7}, avutil.NewOptions(nil))
		if err != nil {
			t.Fatal(err)
		}
		data := testmedia.Noise(size)
		if got, err := convert(t, decoder, data); err != nil || !bytes.Equal(got, data) {
			t.Errorf("%s: error %v, got %x, want %x", format, err, got, data)
		}
		if _, err := convert(t, decoder, data[:1]); err == nil {
			t.Errorf("%s: a short packet gives no error", format)
		}
	}
}

// TestPalette checks that a packet without a palette uses the last palette from the side data.
func TestPalette(t *testing.T) {
	stream := avcodec.Parameters{PixelFormat: avutil.PixelFormatPAL8, Width: 4, Height: 2, BitsPerCodedSample: 4}
	decoder, err := newDecoder(&stream, avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	palette := testmedia.Noise(paletteSize)
	packet := avcodec.Packet{Data: []byte{0x12, 0x34, 0x56, 0x78}}
	packet.SideData.Set(avcodec.SidePalette, palette)
	for range 2 {
		err := decoder.Decode(&packet, func(f *avutil.Frame) error {
			if want := []byte{1, 2, 3, 4, 5, 6, 7, 8}; !bytes.Equal(f.Data[0], want) || !bytes.Equal(f.Data[1], palette) {
				t.Errorf("got the pixels %x and the palette %x", f.Data[0], f.Data[1][:8])
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		packet.SideData = nil
	}
}

// TestLayouts checks the pixels of files that have a different layout.
func TestLayouts(t *testing.T) {
	count := func(size int) []byte {
		data := make([]byte, size)
		for i := range data {
			data[i] = byte(i)
		}
		return data
	}
	for _, c := range []struct {
		tag                 string
		format              avutil.PixelFormat
		width, height, bits int
		extradata           string
		data, want          []byte
	}{
		{"WRAW", avutil.PixelNone, 1, 2, 24, "", count(8), []byte{4, 5, 6, 0, 1, 2}},
		{"raw ", avutil.PixelNone, 1, 2, 24, "", count(6), []byte{0, 1, 2, 3, 4, 5}},
		{"YV12", avutil.PixelNone, 2, 2, 0, "", count(6), []byte{0, 1, 2, 3, 5, 4}},
		{"yuv2", avutil.PixelNone, 2, 1, 0, "", count(4), []byte{0, 0x81, 2, 0x83}},
		{"b64a", avutil.PixelNone, 1, 1, 0, "", count(8), []byte{2, 3, 4, 5, 6, 7, 0, 1}},
		{"BIT\x00", avutil.PixelFormatGRAY16LE, 2, 1, 12, "", []byte{0xFF, 0xF1, 0x23}, []byte{0xFF, 0xFF, 0x31, 0x12}},
		{"BIT\x10", avutil.PixelFormatGRAY16LE, 2, 1, 12, "", []byte{0xF1, 0xFF, 0x00, 0x23}, []byte{0xFF, 0xFF, 0x31, 0x12}},
		{zeroTag, avutil.PixelFormatGRAY8, 2, 2, 8, "BottomUp\x00", count(4), []byte{2, 3, 0, 1}},
		{"B1W0", avutil.PixelNone, 9, 2, 1, "", count(4), count(4)},
	} {
		stream := avcodec.Parameters{PixelFormat: c.format, Width: c.width, Height: c.height, BitsPerCodedSample: c.bits,
			Tag: binary.LittleEndian.Uint32([]byte(c.tag)), Extradata: []byte(c.extradata)}
		decoder, err := newDecoder(&stream, avutil.NewOptions(nil))
		if err != nil {
			t.Errorf("%q: %v", c.tag, err)
			continue
		}
		if got, err := convert(t, decoder, c.data); err != nil || !bytes.Equal(got, c.want) {
			t.Errorf("%q: error %v, got %x, want %x", c.tag, err, got, c.want)
		}
	}
}
