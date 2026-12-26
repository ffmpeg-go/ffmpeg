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

package sipr

import (
	_ "embed"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, nil) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, nil) }

// TestParser divides a stream into frames. The bit rate gives their size.
func TestParser(t *testing.T) {
	data := make([]byte, 100)
	for rate, size := range map[int64]int{16000: 20, 8500: 19, 6500: 29, 5000: 37} {
		parser, stream := avcodec.NewParser("sipr"), &avcodec.Parameters{BitRate: rate}
		if frame, used := parser.Parse(stream, data, avutil.NoTimestamp, avutil.NoTimestamp, -1); len(frame) != size || used != size {
			t.Errorf("%d bits each second: got a frame of %d bytes and %d used bytes, want %d", rate, len(frame), used, size)
		}
	}
}
