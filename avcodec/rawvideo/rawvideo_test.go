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
	"testing"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/testmedia"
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
		size, err := avutil.ImageSize(format, 9, 7)
		if err != nil {
			continue // A hardware format has no pixels in memory.
		}
		decoder, err := newDecoder(&avcodec.Parameters{PixelFormat: format, Width: 9, Height: 7}, avutil.NewOptions(nil))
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

// TestPalette checks that a packet without a palette uses the last palette again.
func TestPalette(t *testing.T) {
	decoder, err := newDecoder(&avcodec.Parameters{PixelFormat: avutil.PixelFormatPAL8, Width: 4, Height: 2}, avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	full := testmedia.Noise(8 + paletteSize)
	if _, err := convert(t, decoder, full); err != nil {
		t.Fatal(err)
	}
	if got, err := convert(t, decoder, full[:8]); err != nil || !bytes.Equal(got, full) {
		t.Errorf("error %v, got %x, want %x", err, got, full)
	}
}
