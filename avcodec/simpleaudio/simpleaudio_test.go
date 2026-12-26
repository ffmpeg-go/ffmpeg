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

package simpleaudio

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"fmt"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

//go:embed testdata/decoders.txt
var decoders string

// correct writes a correct header in a packet with random numbers.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	size, channels := len(packet), p.Layout.Channels
	if size < 8 {
		return
	}
	switch p.ID {
	case "bmv_audio":
		packet[0] = byte(size / bmvBlock)
	case "misc4":
		if start := size%36 - misc4Bytes - 1; start == 5 {
			copy(packet, "\x00\x00\x01\x1b")
		} else if start == 3 {
			copy(packet, "\x01\x1b")
		}
		for i := misc4Bytes; i < size; i += misc4Bytes + 1 {
			packet[i] = 0x55
		}
		packet[size-1] = 0x55
	case "qoa":
		samples := (size-qoaHeader-channels*qoaState)/(8*channels)*qoaSlice - 3
		copy(packet, []byte{byte(channels), 0, 0xac, 0x44, byte(samples >> 8), byte(samples), byte(size >> 8), byte(size)})
	case "smackaudio":
		binary.LittleEndian.PutUint32(packet, uint32(size/4*4))
		packet[4] = packet[4]&^7 | 1 | byte(channels-1)<<1
		if p.BitsPerCodedSample == 16 {
			packet[4] |= 4
		}
	case "westwood_snd1":
		samples := uint16(size)
		if packet[4]&3 != 0 {
			samples *= 2 // The packet is compressed.
		}
		binary.LittleEndian.PutUint16(packet, samples)
		binary.LittleEndian.PutUint16(packet[2:], uint16(size))
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// acmStream returns a stream of Interplay ACM with random codes.
//
// Parameters:
//   - level: the binary logarithm of the number of columns.
//   - rows, blocks: the number of rows in a block and the number of blocks.
func acmStream(level, rows, blocks int) []byte {
	random := bitio.NewReader(testmedia.Noise(blocks * rows * 4 << level))
	w := bitio.NewLittleWriter(nil)
	kinds := []int{0, 3, 4, 5, 6, 7, 17, 18, 19, 20, 21, 22, 23, 24, 26, 27, 29}
	for range blocks {
		w.Bits(4, random.Bits(4))
		w.Bits(16, random.Bits(8))
		for column := range 1 << level {
			kind := kinds[int(random.Bits(8))%len(kinds)]
			if column&7 == 7 {
				kind = 16 // Not each column can have so many bits, because a block has at most one byte for each sample.
			}
			w.Bits(5, uint32(kind))
			switch g := acmGroups[kind]; {
			case g.count > 0:
				for i := 0; i < rows; i += g.count {
					w.Bits(g.bits, random.Bits(16)%uint32(g.codes))
				}
			case kind > 16:
				for i := 0; i < rows; i++ {
					index := random.Bits(acmPrefixBits)
					code := acmPrefixes[kind][index]
					w.Bits(int(code.bits), index&(1<<code.bits-1))
					if code.isPair {
						i++
					}
				}
			case kind > 0:
				for range rows {
					w.Bits(kind, random.Bits(kind))
				}
			}
		}
	}
	w.Align()
	return w.Bytes()
}

// TestACM decodes streams with correct blocks. A block does not start at the start of a packet.
func TestACM(t *testing.T) {
	for _, test := range []struct {
		level, rows, samples, channels, packet int
		want                                   string
	}{
		{7, 16, 0, 2, 1000, "s16 20 20480 1 3455f2a236089c71"},
		{3, 90, 0, 1, 5000, "s16 20 14400 1 e37d614f7599dad0"},
		{9, 5, 30000, 1, 512, "s16 12 30000 25 779a550d3205f2c6"},
		{10, 3, 0, 2, 777, "s16 20 30720 0 448ac2e0cc84a0f2"},
		{0, 2000, 0, 1, 900, "s16 20 40000 1 6583c57bf96d1b64"},
		{11, 2, 0, 1, 4096, "s16 20 81920 1 3fe0ecbf92134927"},
	} {
		t.Run(fmt.Sprint(test.level), func(t *testing.T) {
			header := make([]byte, acmHeader)
			binary.LittleEndian.PutUint32(header[4:], uint32(test.samples))
			binary.LittleEndian.PutUint16(header[12:], uint16(test.rows<<4|test.level))
			stream := &avcodec.Parameters{
				Type: avcodec.Audio, SampleRate: 22050, Layout: avutil.DefaultLayout(test.channels), Extradata: header,
			}
			packets := slices.Collect(slices.Chunk(acmStream(test.level, test.rows, 20), test.packet))
			codectest.CheckSummary(t, test.want, "interplayacm", stream, packets, nil)
		})
	}
}

// BenchmarkACM measures the speed of the decoder for Interplay ACM.
func BenchmarkACM(b *testing.B) {
	const level, rows, blocks = 7, 16, 20
	header := make([]byte, acmHeader)
	binary.LittleEndian.PutUint16(header[12:], rows<<4|level)
	packet := &avcodec.Packet{Data: acmStream(level, rows, blocks)}
	for b.Loop() {
		d, err := newACM(&avcodec.Parameters{Layout: avutil.DefaultLayout(1), Extradata: header}, nil)
		if err != nil {
			b.Fatal(err)
		}
		if err := d.Decode(packet, func(*avutil.Frame) error { return nil }); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*blocks*rows<<level), "ns/sample")
}

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }

// TestMisc4Parser divides a stream into frames that start with a marker.
func TestMisc4Parser(t *testing.T) {
	for rate, marker := range map[int][]byte{8000: {0, 0, 1, 0x1B}, 32000: {0, 0, 2, 0xB2}} {
		var packets [][]byte
		for i := range 20 {
			packets = append(packets, append(bytes.Clone(marker), bytes.Repeat([]byte{byte(i + 5)}, 30+i)...))
		}
		data := bytes.Join(packets, nil)
		for _, block := range []int{1, 7, 100, len(data)} {
			parser, stream := avcodec.NewParser("misc4"), &avcodec.Parameters{SampleRate: rate}
			var got [][]byte
			for rest := data; ; {
				part := rest[:min(block, len(rest))]
				frame, used := parser.Parse(stream, part, avutil.NoTimestamp, avutil.NoTimestamp, -1)
				if rest = rest[used:]; len(frame) > 0 {
					got = append(got, bytes.Clone(frame))
				} else if len(part) == 0 {
					break
				}
			}
			// FFmpeg does not find a marker in the first 4 bytes of a call.
			if block == len(data) && !slices.EqualFunc(got, packets, bytes.Equal) {
				t.Errorf("rate %d: got %d packets, want %d", rate, len(got), len(packets))
			}
			if !bytes.Equal(bytes.Join(got, nil), data) {
				t.Errorf("rate %d, block size %d: the parser changed the data", rate, block)
			}
		}
	}
}
