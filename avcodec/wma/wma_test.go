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

package wma_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avcodec/wma"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// recordings is the directory with the streams from scripts/make-recordings.sh.
const recordings = "testdata"

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckRecordings(t, recordings) }

// FuzzDecoders gives changed packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzRecordings(f, recordings) }

// BenchmarkDecoders measures the speed of the decoders.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkRecordings(b, recordings) }

// TestXMAParser examines the durations of packets. The first packet of a stream tells how many packets of other streams follow.
func TestXMAParser(t *testing.T) {
	const packetSize = 2048
	data := make([]byte, 3*packetSize)
	data[0], data[3] = 5<<2, 1 // This packet has 5 frames. The next one is for a different stream.
	data[packetSize] = 7 << 2
	data[2*packetSize] = 1 << 2
	p := avcodec.NewParser("xma2")
	stream := &avcodec.Parameters{Type: avcodec.Audio, ID: "xma2"}
	for _, test := range []struct {
		data     []byte
		duration int
	}{{data[:packetSize], 5 * 512}, {data[packetSize:][:packetSize], 0}, {data[2*packetSize:], 512}} {
		frame, _ := p.Parse(stream, test.data, avutil.NoTimestamp, avutil.NoTimestamp, 0)
		if len(frame) != packetSize || p.Duration != test.duration {
			t.Errorf("got %d bytes with the duration %d, want %d", len(frame), p.Duration, test.duration)
		}
	}
}
