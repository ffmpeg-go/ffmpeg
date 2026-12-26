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

package tak

import (
	"bytes"
	_ "embed"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// frameSizes contains the codes of the frame sizes in the test streams, for each sample rate.
var frameSizes = map[int]uint32{8000: 3, 16000: 3, 32000: 9, 44100: 5, 96000: 4}

// appendHeader writes the header of a frame.
//
// Parameters:
//   - w: the writer, which is empty.
//   - p: the format of the stream.
//   - flags: the flags of the frame.
//   - last: the number of samples in the last frame.
func appendHeader(w *bitio.LittleWriter, p *avcodec.Parameters, flags uint32, last int) {
	channels := p.Layout.Channels
	w.Bits(16, syncWord)
	w.Bits(24, flags)
	if flags&flagLast != 0 {
		w.Bits(16, uint32(last-1))
	}
	if flags&flagInfo != 0 {
		codec := Stereo
		if channels > 2 {
			codec = Multichannel
		}
		w.Bits(10, uint32(codec))
		w.Bits(4, frameSizes[p.SampleRate])
		w.Bits(32, 100000) // The number of samples.
		w.Bits(3+3, 0)
		w.Bits(18, uint32(p.SampleRate-leastRate))
		w.Bits(5, uint32(p.BitsPerCodedSample-8))
		w.Bits(4, uint32(channels-1))
		if channels > 2 {
			w.Bits(7, 1|1<<6)
			for i := range channels {
				w.Bits(6, uint32(1+i))
			}
		} else {
			w.Bits(1, 0)
		}
		w.Bits(6, 0)
		w.Align()
	}
	w.Bits(8*checksumSize, checksums.Update(0xB704CE, w.Bytes()))
}

// correct writes a header to a packet with random numbers. Some of the packets have the last frame, with fewer samples.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	flags, last := uint32(flagInfo), 0
	if kind := int(packet[len(packet)-1]); kind < 128 {
		flags |= flagLast
		last = 1 + kind*kind/16
	}
	w := bitio.NewLittleWriter(nil)
	appendHeader(&w, p, flags, last)
	n := copy(packet, w.Bytes())
	if p.Layout.Channels > 2 && n < len(packet) {
		packet[n] &^= 1 // The channels do not have links.
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders examines that incorrect packets do not cause a panic.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// generator makes frames with random numbers in all the parts of the format.
type generator struct {
	bitio.LittleWriter
	*rand.Rand
	p       *avcodec.Parameters
	segment int // The number of samples in a segment of the residual.
	unit    int // The unit for the size of a part.
}

// noise writes random bits and returns them.
//
// Parameters:
//   - n: the number of bits.
func (g *generator) noise(n int) int {
	v := g.IntN(1 << n)
	g.Bits(n, uint32(v))
	return v
}

// chance writes a flag, which is true in one of n calls, and returns it.
//
// Parameters:
//   - n: the mean number of calls for a true flag.
func (g *generator) chance(n int) bool {
	if g.IntN(n) == 0 {
		g.Bits(1, 1)
		return true
	}
	g.Bits(1, 0)
	return false
}

// shift writes a number of bits from 0 to 4 and returns it.
func (g *generator) shift() int {
	if g.chance(3) {
		n := g.IntN(4)
		g.Bits(4, uint32(n))
		return n + 1
	}
	return 0
}

// codes writes random values.
//
// Parameters:
//   - mode: the type of the code.
//   - count: the number of values.
func (g *generator) codes(mode, count int) {
	if mode == 0 {
		return
	}
	c := codeOf(mode)
	for range count {
		if v := uint32(g.noise(c.size)); v < c.escape || !g.chance(2) || v|1<<c.size < c.escape2 {
			continue
		}
		zeros := g.IntN(10)
		if g.Bits(zeros, 0); zeros < 9 {
			g.Bits(1, 1)
			continue
		}
		size := g.noise(3)
		if size == 7 {
			size += g.IntN(10)
			g.Bits(5, uint32(size-7))
		}
		g.noise(size)
	}
}

// residual writes the residual of a part.
//
// Parameters:
//   - count: the number of values.
func (g *generator) residual(count int) {
	segments, most := (count+g.segment/2)/g.segment, g.p.BitsPerCodedSample
	mode, isSplit := g.IntN(most), segments > 1 && segments <= mostSegments && g.IntN(3) > 0
	if !isSplit {
		g.Bits(1, 0)
		g.Bits(6, uint32(mode))
		g.codes(mode, count)
		return
	}
	g.Bits(1, 1)
	g.Bits(6, uint32(mode))
	modes := []int{mode}
	for len(modes) < segments {
		change := g.IntN(7)
		if mode < 5 || mode > most {
			change = 6
		}
		g.Bits(min(change+1, 6), 1<<change&63)
		switch change {
		case 1:
			mode--
		case 2:
			mode++
		case 3, 4, 5:
			if g.chance(2) {
				mode -= change - 1
			} else {
				mode += change - 1
			}
		case 6:
			mode = g.IntN(most)
			g.Bits(6, uint32(mode))
		}
		modes = append(modes, mode)
	}
	for _, mode := range modes[:segments-1] {
		g.codes(mode, g.segment)
	}
	g.codes(modes[segments-1], count-(segments-1)*g.segment)
}

// channel writes a channel.
//
// Parameters:
//   - samples: the number of samples.
func (g *generator) channel(samples int) {
	g.noise(g.p.BitsPerCodedSample - g.shift())
	g.noise(2)
	positions := []int{0}
	for last := 0; len(positions) < mostParts; {
		last += 1 + g.IntN(20)
		if last > 63 || last*g.unit >= samples-1 {
			break
		}
		positions = append(positions, last)
	}
	g.Bits(3, uint32(len(positions)-1))
	for _, position := range positions[1:] {
		g.Bits(6, uint32(position))
	}
	before := 0
	for i, position := range positions {
		size := samples - 1 - position*g.unit
		if i+1 < len(positions) {
			size = (positions[i+1] - position) * g.unit
		}
		g.part(size, before)
		before = size
	}
}

// part writes a part of a channel.
//
// Parameters:
//   - size: the number of samples in the part.
//   - before: the number of samples in the part before this one.
func (g *generator) part(size, before int) {
	kind := g.IntN(len(tapCounts))
	order := tapCounts[kind]
	if order > size || g.IntN(4) == 0 {
		g.Bits(1, 0)
		g.residual(size)
		return
	}
	g.Bits(1, 1)
	g.Bits(4, uint32(kind))
	if before > 0 && order <= before && g.IntN(2) == 0 {
		g.Bits(1, 1)
	} else {
		if before > 0 {
			g.Bits(1, 0)
		}
		g.Bits(2, uint32(g.IntN(3)))
		g.residual(order)
		size -= order
	}
	g.shift()
	tapSize := 6 + g.noise(1)
	if g.chance(2) {
		g.Bits(3, uint32(g.IntN(7)))
	}
	g.noise(20 + 2*tapSize)
	if order > 4 {
		most, n := tapSize-g.noise(1), 0
		for i := 4; i < order; i++ {
			if i&3 == 0 {
				n = most - g.noise(2)
			}
			g.noise(n)
		}
	}
	g.residual(size)
}

// mix writes the parameters for a channel that depends on a different channel.
//
// Parameters:
//   - algorithm: how the channel depends on the other one.
func (g *generator) mix(algorithm int) {
	switch algorithm {
	case 4, 5:
		g.shift()
		g.noise(10)
	case 6, 7:
		g.shift()
		order := 8 << g.noise(1)
		g.noise(2)
		for range order / 4 {
			size := 14 - g.noise(3)
			for range 4 {
				g.noise(size)
			}
		}
	}
}

// frame makes a frame.
//
// Parameters:
//   - flags: the flags of the frame.
//   - samples: the number of samples for each channel.
func (g *generator) frame(flags uint32, samples int) []byte {
	g.LittleWriter = bitio.NewLittleWriter(nil)
	appendHeader(&g.LittleWriter, g.p, flags, samples)
	channels := g.p.Layout.Channels
	switch {
	case samples < shortFrame:
		for range channels * samples {
			g.noise(g.p.BitsPerCodedSample)
		}
	case channels <= 2:
		for range channels {
			g.channel(samples)
		}
		if channels == 2 {
			if g.chance(2) {
				g.noise(6)
			}
			g.mix(g.algorithm(8, samples))
		}
	case g.chance(4):
		// Each channel after the first one depends on a channel before it.
		g.Bits(4, uint32(channels-1))
		g.Bits(5, 0)
		var kinds []int
		for i := 1; i < channels; i++ {
			kind := g.algorithm(4, samples)
			if kind == 1 {
				kind = 0 // This kind is for a channel that is not in the list.
			}
			kinds = append(kinds, kind)
			g.Bits(4, uint32(i))
			g.Bits(1, 1)
			g.Bits(2, uint32(kind))
			g.Bits(4, uint32(g.IntN(i)))
		}
		g.channel(samples)
		for _, kind := range kinds {
			g.channel(samples)
			g.mix([]int{1, 3, 4, 6}[kind])
		}
	default:
		// The bit of the flag is zero.
		for range channels {
			g.channel(samples)
		}
	}
	g.Bits(24, 0) // The checksum. The decoder does not examine it.
	g.Bits(24, 0) // The decoder makes sure that sufficient bits follow a part.
	return append([]byte(nil), g.Bytes()...)
}

// algorithm selects how a channel depends on a different one. Short frames cannot have a filter.
//
// Parameters:
//   - count: the number of possible values.
//   - samples: the number of samples for each channel.
func (g *generator) algorithm(count, samples int) int {
	if samples <= shortestMixed {
		return g.IntN(count * 3 / 4)
	}
	return g.IntN(count)
}

// streams calls a function for some streams with different formats.
//
// Parameters:
//   - call: the function gets the format, the packets, and the result of the C version.
func streams(call func(name string, p *avcodec.Parameters, packets [][]byte, want string)) {
	for i, c := range []struct {
		channels, depth, rate, samples int
		want                           string
	}{
		{1, 16, 44100, 8192, "s16p 29 173696 0 0e0e4780fad72d56"},
		{2, 16, 44100, 8192, "s16p 29 173696 0 461a03ddd3a2f9d9"},
		{2, 8, 16000, 16000 * 8 >> 5, "u8p 28 85648 1 c146ef1d84ed1d76"},
		{2, 24, 96000, 4096, "s32p 29 87680 0 d9ad87ab1423f37f"},
		{1, 24, 8000, 8000 * 8 >> 5, "s32p 29 43664 0 c52802fd84db693b"},
		{6, 16, 32000, 2048, "s16p 29 44672 0 765a1750bfd5da25"},
		{4, 24, 44100, 8192, "s32p 29 173696 0 8f412840557e73b5"},
	} {
		p := &avcodec.Parameters{
			Type: avcodec.Audio, SampleRate: c.rate, Layout: avutil.ChannelLayout{Channels: c.channels}, BitsPerCodedSample: c.depth,
		}
		size := decoder{}
		size.setRate(c.rate)
		g := generator{Rand: rand.New(rand.NewPCG(1, uint64(i))), p: p, segment: size.segment, unit: size.partUnit}
		packets := [][]byte{g.frame(flagInfo, c.samples)}
		for range 20 {
			packets = append(packets, g.frame(0, c.samples))
		}
		for _, samples := range []int{1, 15, 16, 17, 100, 257, 258, 1000} {
			packets = append(packets, g.frame(flagLast, samples))
		}
		call(fmt.Sprintf("%dch-%dbit-%dHz", c.channels, c.depth, c.rate), p, packets, c.want)
	}
}

// TestStreams compares the samples of correct streams with the samples of the C version.
func TestStreams(t *testing.T) {
	streams(func(name string, p *avcodec.Parameters, packets [][]byte, want string) {
		t.Run(name, func(t *testing.T) { codectest.CheckSummary(t, want, "tak", p, packets, nil) })
	})
}

// TestParser divides streams into packets.
func TestParser(t *testing.T) {
	streams(func(name string, p *avcodec.Parameters, packets [][]byte, _ string) {
		// Each frame must have a header with a checksum, thus the test uses the packets from the generator.
		data := bytes.Join(packets, nil)
		for _, block := range []int{1, 100, 5000, len(data)} {
			if got := codectest.Parse(t, "tak", data, block); !slices.EqualFunc(got, packets, bytes.Equal) {
				t.Errorf("%s: blocks of %d bytes give %d packets, want %d", name, block, len(got), len(packets))
			}
		}
	})
}

// TestParseInfo reads the description of a stream.
func TestParseInfo(t *testing.T) {
	p := &avcodec.Parameters{SampleRate: 44100, Layout: avutil.ChannelLayout{Channels: 3}, BitsPerCodedSample: 24}
	w := bitio.NewLittleWriter(nil)
	appendHeader(&w, p, flagInfo, 0)
	got, err := ParseInfo(w.Bytes()[5:])
	want := Info{
		Codec: Multichannel, SampleRate: 44100, Channels: 3, Depth: 24, Layout: 7, Samples: 100000, FrameSamples: 8192,
	}
	if err != nil || got != want {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}
	if _, err := ParseInfo(bytes.Repeat([]byte{0xFF}, 20)); err == nil {
		t.Error("an incorrect frame size gives no error")
	}
}

// BenchmarkStreams measures the speed of the decoder.
func BenchmarkStreams(b *testing.B) {
	streams(func(name string, p *avcodec.Parameters, packets [][]byte, _ string) {
		b.Run(name, func(b *testing.B) {
			d, err := newDecoder(p, nil)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			count := 0
			for b.Loop() {
				for _, data := range packets {
					// One of the short frames has an error.
					_ = d.Decode(&avcodec.Packet{Data: data}, func(f *avutil.Frame) error {
						count += f.Samples * f.Layout.Channels
						return nil
					})
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(count), "ns/sample")
		})
	})
}
