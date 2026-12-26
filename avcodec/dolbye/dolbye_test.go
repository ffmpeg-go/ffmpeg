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

package dolbye

import (
	_ "embed"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

const metadataWords = 34 // The size of the metadata in a test packet.

// correct writes a correct header in a packet with random numbers. The number of bits for a sample, such as 2411, gives the
// number of bits in a word and then the program configuration. If the number of bits in a word is odd, the packet has keys.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	config, wordBits := p.BitsPerCodedSample%100, p.BitsPerCodedSample/100
	hasKey := wordBits & 1
	wordBits -= hasKey
	wordSize := (wordBits + 7) / 8
	extension, meter := len(packet)%3, len(packet)%5
	overhead := metadataWords + 2 + 5*hasKey + 4
	for _, size := range []int{extension, meter} {
		if size > 0 {
			overhead += size + 1 + hasKey
		}
	}
	channels := channelCounts[config]
	size := min((len(packet)/wordSize-overhead)/(2*channels), 1023)
	if size <= 0 {
		return
	}
	random := bitio.NewReader(append([]byte(nil), packet[len(packet)/2:]...))
	w := bitio.NewWriter(nil)
	w.Bits(4, 0)
	w.Bits(10, metadataWords)
	w.Bits(6, uint32(config))
	w.Bits(4, uint32(len(packet)%5+1))
	w.Bits(4, 1)
	w.Bits(32, 0)
	w.Bits(32, 0)
	w.Bits(24, 0)
	for i := range channels {
		w.Bits(10, uint32(size*(i&3+5)/8))
	}
	w.Bits(8, uint32(extension))
	w.Bits(8, uint32(meter))
	for range programCounts[config] {
		w.Bits(10, 0)
	}
	for i := range channels {
		start, end := uint32(random.Bits(6)), uint32(random.Bits(6))
		if i&1 == 0 {
			end = start
		}
		w.Bits(5, 0)
		w.Bits(10, 930+start)
		w.Bits(10, 930+end)
	}
	w.Align()
	fields := bitio.NewReader(append(w.Bytes(), make([]byte, 64)...))

	words := []uint32{map[int]uint32{16: 0x078e, 20: 0x0788e, 24: 0x07888e}[wordBits] | uint32(hasKey)}
	key := uint32(0)
	if hasKey != 0 {
		key = uint32(random.Bits(wordBits))
		words = append(words, key)
	}
	for range metadataWords {
		words = append(words, uint32(fields.Bits(wordBits))^key)
	}
	for i, word := range words {
		word <<= 8*wordSize - wordBits
		for j := range wordSize {
			packet[i*wordSize+j] = byte(word >> (8 * (wordSize - 1 - j)))
		}
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoder.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of the decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }

// TestParser examines the format that the parser reads from a packet.
func TestParser(t *testing.T) {
	packet := make([]byte, 6000)
	correct(&avcodec.Parameters{BitsPerCodedSample: 2111}, packet)
	parent, stream := new(avcodec.Parser), new(avcodec.Parameters)
	frame, used := new(parser).Parse(parent, stream, packet)
	if len(frame) != len(packet) || used != len(packet) || parent.Duration != frameSamples {
		t.Errorf("got %d bytes, %d used, duration %d", len(frame), used, parent.Duration)
	}
	if stream.Layout.Channels != 6 || stream.SampleRate != sampleRates[len(packet)%5+1] {
		t.Errorf("got %d channels, sample rate %d", stream.Layout.Channels, stream.SampleRate)
	}
	if _, used := new(parser).Parse(parent, stream, packet[:40]); used != 40 {
		t.Errorf("got %d bytes used for a packet that is too short", used)
	}
}
