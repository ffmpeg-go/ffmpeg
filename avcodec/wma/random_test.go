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

package wma

import (
	"encoding/binary"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// randomStream describes a stream with random numbers. No encoder for these codecs is available, but almost all numbers are
// correct data for a decoder.
type randomStream struct {
	name       string
	tag        uint16 // The identifier in a WAV file.
	kind       kind
	channels   int
	rate       int
	sampleBits int
	flags      uint16
	streams    int // The number of streams, for XMA.
	packetSize int
	packets    int
	ones       float64 // The part of the bits that are ones.
}

// randomStreams has the streams in testdata without an encoder.
var randomStreams = []randomStream{
	{"pro_mono", 0x162, kindPro, 1, 16000, 16, 0x50, 0, 2400, 6, 0.4},
	{"pro_stereo", 0x162, kindPro, 2, 16000, 24, 0xd8, 0, 6000, 6, 0.4},
	{"pro_stereo_simple", 0x162, kindPro, 2, 16000, 16, 0, 0, 3000, 8, 0.5},
	{"pro_5.1", 0x162, kindPro, 6, 16000, 24, 0xd0, 0, 9000, 5, 0.4},
	{"pro_7.1", 0x162, kindPro, 8, 32000, 16, 0x68, 0, 24000, 2, 0.35},
	{"lossless_s16", 0x163, kindLossless, 2, 16000, 16, 0x50, 0, 4000, 6, 0.33},
	{"lossless_s16_simple", 0x163, kindLossless, 2, 16000, 16, 0x100, 0, 3000, 7, 0.3},
	{"lossless_s24", 0x163, kindLossless, 2, 16000, 24, 0x150, 0, 4000, 6, 0.4},
	{"lossless_s24_4.0", 0x163, kindLossless, 4, 16000, 24, 0x98, 0, 9000, 4, 0.33},
	{"xma2_stereo", 0x166, kindXMA, 2, 44100, 16, xmaFlags, 1, xmaPacketSize, 16, 0.3},
	{"xma2_5.1", 0x166, kindXMA, 6, 48000, 16, xmaFlags, 3, xmaPacketSize, 24, 0.3},
}

// header returns the header of the stream.
func (s *randomStream) header() []byte {
	if s.kind == kindXMA {
		data := make([]byte, 34)
		binary.LittleEndian.PutUint16(data, uint16(s.streams))
		return data
	}
	data := make([]byte, 18)
	binary.LittleEndian.PutUint16(data, uint16(s.sampleBits))
	binary.LittleEndian.PutUint16(data[14:], s.flags)
	return data
}

// frameReader decodes one frame after the other, without packets.
type frameReader struct {
	*packets
	decode func(r *bitio.Reader) bool
}

// reader makes a decoder for one of the streams.
//
// Parameters:
//   - t: the test.
//   - channels: the number of channels.
func (s *randomStream) reader(t *testing.T, channels int) frameReader {
	if s.kind != kindLossless {
		p, err := newProStream(s.kind, s.packetSize, uint32(s.flags), s.rate, s.sampleBits, channels)
		if err != nil {
			t.Fatal(err)
		}
		p.planes = func() [][]float32 {
			planes := make([][]float32, channels)
			for i := range planes {
				planes[i] = make([]float32, p.frameSize)
			}
			return planes
		}
		return frameReader{&p.packets, p.decode}
	}
	d, err := newLosslessDecoder(&avcodec.Parameters{
		Extradata: s.header(), BlockAlign: s.packetSize, SampleRate: s.rate, Layout: avutil.ChannelLayout{Channels: channels},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := &d.(*losslessDecoder).packets
	return frameReader{p, p.decode}
}

// bitList has bits that a program can change.
type bitList []bool

// set writes a number at the start.
//
// Parameters:
//   - n: the number of bits.
//   - v: the number.
func (b bitList) set(n, v int) {
	for i := range n {
		b[i] = v>>(n-1-i)&1 != 0
	}
}

// frame makes a frame that is correct after some other frames. The last bit tells if the packet has more frames.
//
// Parameters:
//   - t: the test.
//   - random: the source of the numbers.
//   - channels: the number of channels.
//   - before: the frames before this one.
func (s *randomStream) frame(t *testing.T, random *rand.Rand, channels int, before []bitList) bitList {
	const least = 100 // A shorter frame does not have samples.
	most := min(s.packetSize*8*9/10, 1<<17)
	b := make(bitList, most+4096)
	size := 0
	for attempt := range 5000 {
		if attempt%500 == 0 { // Start again with other numbers.
			for i := range b {
				b[i] = random.Float64() < s.ones
			}
		}
		p := s.reader(t, channels)
		p.isLost = false
		run := func(b bitList) int {
			p.savedBits = len(b)
			p.saved = bitio.NewWriter(make([]byte, 0, len(b)/8+1+tailBytes))
			for _, bit := range b {
				p.saved.Flag(bit)
			}
			w := p.saved
			r := bitio.NewReader(w.Bytes())
			p.decode(&r)
			return r.Position()
		}
		for _, f := range before { // Only the state of WMA Lossless has an effect on the size of a frame.
			if run(f); p.isLost {
				t.Fatal("a frame is not correct")
			}
		}
		if p.hasSizes {
			b.set(p.sizeBits, size)
		}
		end := run(b)
		switch {
		case !p.isLost && end > least && end < most:
			return b[:end]
		case p.hasSizes && end > least && size != end+2:
			size = end + 2 // The size can be correct now.
		default:
			// Most errors come from the last bits. If a frame is too large, change more bits.
			i := end - 1 - int(random.ExpFloat64()*float64(2+attempt%500/20))
			if end >= most {
				i = random.IntN(most / 8)
			}
			if i >= p.sizeBits || !p.hasSizes && i >= 0 {
				b[i] = !b[i]
			}
		}
	}
	t.Fatalf("%s: there is no correct frame", s.name)
	return nil
}

// make returns the packets.
//
// Parameters:
//   - t: the test.
//   - seed: the start of the random numbers.
//   - channels: the number of channels.
//   - count: the number of packets.
func (s *randomStream) make(t *testing.T, seed uint64, channels, count int) (list [][]byte) {
	random := rand.New(rand.NewPCG(seed, 1))
	sizeBits := s.reader(t, channels).sizeBits
	var frames []bitList
	var stream bitList // The frames that are not in a packet yet.
	left := 0          // The number of bits that belong to a frame from the last packet.
	for i := range count {
		var w bitio.Writer
		w.Bits(4, uint32(i))
		w.Bits(2, 0)
		w.Bits(sizeBits, uint32(left))
		if s.kind == kindXMA {
			w.Bits(3, 0)
			w.Bits(8, uint32(s.streams-1)) // The packets of the streams come in turn.
		}
		space := s.packetSize*8 - w.Len()
		for len(stream) <= space {
			f := s.frame(t, random, channels, frames)
			if i == count-1 && len(stream)+len(f) > space { // The stream ends with a complete frame.
				stream = append(stream, make(bitList, space+1)...)
				break
			}
			if s.kind == kindLossless {
				frames = append(frames, f)
			}
			left = len(stream) + len(f) - space
			f[len(f)-1] = left < 0 // The packet has more frames.
			stream = append(stream, f...)
		}
		for _, bit := range stream[:space] {
			w.Flag(bit)
		}
		stream = stream[space:]
		list = append(list, w.Bytes())
	}
	return list
}

// TestMakeStreams writes WAV files with random streams to the directory from the environment variable WMA_STREAMS. The script
// scripts/make-recordings.sh uses it.
func TestMakeStreams(t *testing.T) {
	directory := os.Getenv("WMA_STREAMS")
	if directory == "" {
		t.Skip("WMA_STREAMS is empty")
	}
	for i, s := range randomStreams {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			streams := max(s.streams, 1)
			lists := make([][][]byte, streams)
			for j := range lists {
				lists[j] = s.make(t, uint64(100*i+j), s.channels/streams, s.packets/streams)
			}
			var data []byte
			for p := range lists[0] {
				for _, list := range lists {
					data = append(data, list[p]...)
				}
			}
			header := s.header()
			file := binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(4+8+18+len(header)+8+len(data)))
			file = binary.LittleEndian.AppendUint32(append(file, "WAVEfmt "...), uint32(18+len(header)))
			file = binary.LittleEndian.AppendUint16(file, s.tag)
			file = binary.LittleEndian.AppendUint16(file, uint16(s.channels))
			file = binary.LittleEndian.AppendUint32(file, uint32(s.rate))
			file = binary.LittleEndian.AppendUint32(file, uint32(s.rate))
			file = binary.LittleEndian.AppendUint16(file, uint16(s.packetSize))
			file = binary.LittleEndian.AppendUint16(file, uint16(s.sampleBits))
			file = append(binary.LittleEndian.AppendUint16(file, uint16(len(header))), header...)
			file = append(binary.LittleEndian.AppendUint32(append(file, "data"...), uint32(len(data))), data...)
			if err := os.WriteFile(filepath.Join(directory, s.name), file, 0o666); err != nil {
				t.Fatal(err)
			}
		})
	}
}
