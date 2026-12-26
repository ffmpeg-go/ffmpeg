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

package adx_test

import (
	"bytes"
	_ "embed"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/adx"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

var (
	//go:embed testdata/encoders.txt
	encoders string
	//go:embed testdata/decoders.txt
	decoders string
)

// correct makes the mark for the end rare.
//
// Parameters:
//   - b: the blocks of all channels.
func correct(_ *avcodec.Parameters, b []byte) {
	for i := 0; i < len(b); i += adx.BlockSize {
		if b[i] != 0xFF || b[i+1] > 16 {
			b[i] &= 0x0F
		}
	}
}

// TestEncoders compares the packets with the packets of the C version.
func TestEncoders(t *testing.T) { codectest.CheckEncodeList(t, encoders) }

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// TestParser divides a stream with other data before its header into the packets of the encoder.
func TestParser(t *testing.T) {
	const rate, channels = 8000, 2
	format := avcodec.Parameters{
		Type: avcodec.Audio, SampleRate: rate, SampleFormat: avutil.SampleS16, Layout: avutil.DefaultLayout(channels),
	}
	other := []byte("other data")
	stream := bytes.Clone(other)
	packets := codectest.Encode(t, "adpcm_adx", &format, nil, testmedia.Audio(rate, channels)[:4*adx.BlockSamples*50])
	packets = packets[:len(packets)-1] // The mark for the end is smaller than the other packets.
	for i := range packets {
		stream = append(stream, packets[i].Data...)
	}
	for _, block := range []int{1, 7, 100, 10000} {
		got := codectest.Parse(t, adx.ID, stream, block)
		if len(got) != len(packets) {
			t.Fatalf("block %d: got %d packets, want %d", block, len(got), len(packets))
		}
		for i := range got {
			want := packets[i].Data
			if i == 0 {
				want = append(bytes.Clone(other), want...)
			}
			if !bytes.Equal(got[i], want) {
				t.Errorf("block %d: packet %d is different", block, i)
			}
		}
	}
}

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }

// BenchmarkEncoders measures the speed of each encoder.
func BenchmarkEncoders(b *testing.B) { codectest.BenchmarkEncoders(b, encoders) }
