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

package speex

import (
	_ "embed"
	"math"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// baseSizes contains the number of bits in a frame of the base layer, for each mode.
var baseSizes = [len(baseModes)]int{5, 43, 119, 160, 220, 300, 364, 492, 79}

// packetWriter changes some bits of a packet.
type packetWriter struct {
	data []byte
	at   int // The number of the next bit.
}

// put writes a number.
//
// Parameters:
//   - v: the number.
//   - bits: its number of bits.
func (w *packetWriter) put(v, bits int) {
	for i := bits - 1; i >= 0; i-- {
		mask := byte(0x80) >> (w.at & 7)
		w.data[w.at/8] &^= mask
		if v>>i&1 != 0 {
			w.data[w.at/8] |= mask
		}
		w.at++
	}
}

// correct writes a mode at the start of each frame and layer. All other bits stay random.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	layers := 2
	if len(p.Extradata) >= 80 {
		layers = int(p.Extradata[40])
	} else if p.Tag == spxn {
		layers = 0
	}
	w := packetWriter{data: packet}
	left := func() int { return 8*len(packet) - w.at }
	choice := int(packet[len(packet)-1])
	for ; ; choice = choice*5 + 1 {
		if choice&15 == 0 && left() > 20 {
			w.put(14, 5) // A message with the parameters for stereo sound.
			w.put(9, 4)
			w.at += 8
		}
		number := choice % len(baseModes)
		if size := baseSizes[number]; size > left()-5 {
			break
		}
		start := w.at
		w.put(number, 5)
		w.at = start + baseSizes[number]
		for layer := range layers {
			mode := 0
			if number != 0 && layer == 0 {
				mode = choice >> 2 % 5
			} else if number != 0 && choice&64 != 0 {
				mode = 1
			}
			if size := wideSizes[mode]; mode == 0 || size > left()-6 {
				w.put(0, 1) // The next layer or the next frame starts with the same bit.
				w.at--
				break
			}
			start := w.at
			w.put(8|mode, 4)
			w.at = start + wideSizes[mode]
		}
	}
	if left() >= 5 {
		w.put(terminator, 5)
	}
	for left() > 0 {
		w.put(0, 1)
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// TestStereoPacket makes sure that the frames in a stereo packet do not overlap. Without parameters for the volume, both
// channels are equal to the mono signal. The C version does not do this correctly, thus the list has no such stream.
func TestStereoPacket(t *testing.T) {
	const frames = 3
	packet := make([]byte, (frames*300+7)/8)
	for i := range packet {
		packet[i] = byte(37*i + 11)
	}
	w := packetWriter{data: packet}
	for i := range frames {
		w.at = i * baseSizes[5]
		w.put(5, 5)
	}

	var results [2][]float32
	for i := range results {
		stream := &avcodec.Parameters{ID: id, SampleRate: 8000, Layout: avutil.ChannelLayout{Channels: i + 1}}
		d, err := newDecoder(stream, nil)
		if err != nil {
			t.Fatal(err)
		}
		err = d.Decode(&avcodec.Packet{Data: packet}, func(f *avutil.Frame) error {
			results[i] = append(results[i], audiodec.Planes[float32](f)[0]...)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	mono, stereo := results[0], results[1]
	if len(mono) != frames*baseFrame || len(stereo) != 2*len(mono) {
		t.Fatalf("got %d mono and %d stereo values", len(mono), len(stereo))
	}
	for i, v := range stereo {
		if want := mono[i/2]; math.Abs(float64(v-want)) > 1e-4*math.Abs(float64(want)) {
			t.Fatalf("value %d is %g, want %g", i, v, want)
		}
	}
}

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }
