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

package qdesign

import (
	_ "embed"
	"encoding/binary"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
)

//go:embed testdata/decoders.txt
var decoders string

// correct makes the frames valid. It writes the headers and the checksums, and changes the bits that cause an error.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	if p.ID == "qdmc" {
		if made, err := newDecoder1(p, nil); err == nil {
			writeNoise(made.(*decoder1), packet)
		}
		copy(packet, label1)
		sum := uint16(checksumSeed1)
		for _, v := range packet[labelSize1:] {
			sum += uint16(v)
		}
		binary.LittleEndian.PutUint16(packet[4:], sum)
		return
	}
	made, err := newDecoder2(p, nil)
	if err != nil {
		return
	}
	d := made.(*decoder2)
	w := frameWriter{d: d, random: lfg.New(binary.LittleEndian.Uint32(packet)), rest: packet[5:]}
	kind := []byte{2, 2, 2, 3, 4, 6}[packet[0]%6]
	d.isType23, d.bandLevels.hasMethods = kind < 4, kind < 4
	w.write()
	// The checksum is 256 times the first byte plus the second byte.
	packet[0] = kind | 0x80
	binary.BigEndian.PutUint16(packet[1:], uint16(len(packet)-3))
	sum := uint16(0)
	packet[3], packet[4] = 0, 0
	for _, v := range packet {
		sum += uint16(v)
	}
	if kind != 3 && kind != 6 {
		binary.BigEndian.PutUint16(packet[3:], sum)
	}
}

// writeNoise makes the levels of the noise in a frame of version 1 valid. The tones stay random.
//
// Parameters:
//   - d: a decoder for the format of the stream.
//   - packet: the packet. The function changes it.
func writeNoise(d *decoder1, packet []byte) {
	w := frameWriter{random: lfg.New(binary.LittleEndian.Uint32(packet)), data: packet}
	d.bits = newSource(packet, len(packet))
	d.bits.Skip(8 * labelSize1)
	for channel := range d.channels {
		for band := range len(d.nodes) - 2 {
			w.retry(&d.bits, func() bool { return d.readNoiseBand(&d.noise[channel][band]) })
		}
	}
}

// frameWriter makes the packets of a frame of version 2.
type frameWriter struct {
	d      *decoder2
	random lfg.Generator
	data   []byte // The contents of the last packet.
	rest   []byte // The memory for the next packets.
}

// write makes the packets.
func (w *frameWriter) write() {
	d, r := w.d, source{}
	choice := w.random.Next()
	w.packet(&r, 13+int(choice&1), 12) // The levels of the tones.
	if choice&6 != 0 {
		if w.packet(&r, gridPacket, 90) {
			for i := 1; i <= int(averageCounts[d.grid][d.bands-1]); i++ {
				for channel := range d.channels {
					w.retry(&r, func() bool { return d.readGridRow(&r, &d.bandLevels.grid[channel][i], 0) })
				}
			}
		}
		if w.packet(&r, firstGridPacket, 60+int(choice>>8&127)) {
			for channel := range d.channels {
				w.retry(&r, func() bool { return d.readGridRow(&r, &d.bandLevels.grid[channel][0], 16) })
			}
		}
		if w.packet(&r, lowBandPacket, 80+int(choice>>16&127)) {
			if !d.isType23 {
				w.data[0], w.data[1] = w.data[0]&3, w.data[1]&0xe0
			}
			r.bits(13)
			for band := range 8 {
				w.retry(&r, func() bool { return d.readSamples(&r, true, band, band+1) })
			}
		}
		w.packet(&r, highBandPacket, 5)
	}
	for _, kind := range [][]int{{17, 20, 21}, {33, 35, 36, 19}, {31, 24}, {46, 22}, {38, 37, 34, 18}}[w.random.Next()%5] {
		w.packet(&r, kind, 10+int(w.random.Next()&63))
	}
	for i := range min(len(w.rest), 1) {
		w.rest[i] = 0
	}
}

// packet writes the header of a packet. The result is false if there is no space.
//
// Parameters:
//   - r: the function sets this reader to the contents of the packet.
//   - kind: the type of the packet.
//   - size: the size of the packet.
func (w *frameWriter) packet(r *source, kind, size int) bool {
	if len(w.rest) < size+2 {
		return false
	}
	w.rest[0], w.rest[1] = byte(kind), byte(size)
	w.data = w.rest[2:][:size]
	*r = newSource(w.data, size)
	w.rest = w.rest[2+size:]
	return true
}

// retry changes bits until a function can read them.
//
// Parameters:
//   - r: the reader that the function uses.
//   - read: the function.
func (w *frameWriter) retry(r *source, read func() bool) {
	const mostTests, mostBytes = 200, 60
	start := r.Position()
	for range mostTests {
		if read() {
			return
		}
		data := w.data
		for i := start / 8; i < min(start/8+mostBytes, len(data)); i++ {
			old := byte(0) // The bits that the reader used before.
			if i == start/8 {
				old = 1<<(start%8) - 1
			}
			data[i] = data[i]&old | byte(w.random.Next())&^old
		}
		r.SetPosition(start)
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }
