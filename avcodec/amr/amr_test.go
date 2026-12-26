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

package amr

import (
	_ "embed"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// correct changes the first bytes of random frames. Most frames are good, and noise frames are frequent.
//
// Parameters:
//   - stream: the format of the stream.
//   - b: the packet.
func correct(stream *avcodec.Parameters, b []byte) {
	f := &formats[0]
	if string(stream.ID) == formats[1].id {
		f = &formats[1]
	}
	const empty = 15
	mode := int(b[0]) % 9
	for at := 0; at < len(b); {
		switch v := b[at]; {
		case v < 40: // The noise mode is the last mode with more than one byte.
			for mode = empty; f.sizes[mode] == 1; mode-- {
			}
		case v < 80:
			mode = empty
		case v < 100:
			mode = int(v) % 16
		}
		if at+int(f.sizes[mode]) > len(b) {
			mode = empty
		}
		quality := byte(4)
		if b[at]&15 == 0 {
			quality = 0
		}
		b[at] = byte(mode)<<3 | quality
		at += int(f.sizes[mode])
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }

// TestParser divides a stream into frames.
func TestParser(t *testing.T) {
	for _, f := range formats {
		var data []byte
		var sizes []int
		for mode, size := range f.sizes {
			data = append(append(data, byte(mode<<3)), make([]byte, size-1)...)
			sizes = append(sizes, int(size))
		}
		for _, block := range []int{1, 7, len(data)} {
			var got []int
			for _, p := range codectest.Parse(t, avcodec.ID(f.id), data, block) {
				got = append(got, len(p))
			}
			if !slices.Equal(got, sizes) {
				t.Errorf("%s with blocks of %d bytes: got frames with the sizes %v, want %v", f.name, block, got, sizes)
			}
		}
	}
}
