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

package dv

import (
	_ "embed"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, nil) }

// FuzzDecoders gives random packets to the decoder.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of the decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, nil) }

// TestAudioParser examines the duration that the parser finds.
func TestAudioParser(t *testing.T) {
	data := make([]byte, audioSize625)
	data[audioPack], data[audioPack+3] = 0xC5, 1<<3
	for _, test := range []struct{ size, block, want int }{
		{audioSize625, audioSize625, 1742 + 5}, {audioSize525, audioSize525, 1452 + 5}, {audioPack + 3, audioSize525, 0},
	} {
		parent, stream := avcodec.NewParser("dvaudio"), &avcodec.Parameters{BlockAlign: test.block}
		if frame, used := parent.Parse(stream, data[:test.size], 0, 0, 0); len(frame) != test.size || used != test.size {
			t.Errorf("%d: got %d bytes, %d used", test.size, len(frame), used)
		}
		if parent.Duration != test.want {
			t.Errorf("%d: got duration %d, want %d", test.size, parent.Duration, test.want)
		}
	}
}
