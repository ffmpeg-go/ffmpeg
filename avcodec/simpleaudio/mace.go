// MACE decoder
// Copyright (c) 2002 Laszlo Torok <torokl@alpha.dfmk.hu>
//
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

// Ported to Go from libavcodec/mace.c in FFmpeg 9.1.

package simpleaudio

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

func init() {
	audiodec.Register(
		audiodec.Codec{
			Name: "mace3", LongName: "MACE (Macintosh Audio Compression/Expansion) 3:1", New: maceFactory(2, 1, (*maceChannel).decode3),
		},
		audiodec.Codec{
			Name: "mace6", LongName: "MACE (Macintosh Audio Compression/Expansion) 6:1", New: maceFactory(1, 2, (*maceChannel).decode6),
		},
	)
}

// maceTable contains the data for one of the codes in a byte. The second half of the codes has the opposite sign.
type maceTable struct {
	shift uint8         // The position of the code in the byte.
	mask  uint8         // The bits of the code.
	moves []int16       // The change of the index for each code.
	steps [128][8]int16 // The difference for each index and code.
}

// maceTables contains the tables for the three codes of a byte, with the lowest bits first.
var maceTables = [3]maceTable{
	{shift: 0, mask: 7, moves: maceMoves3[:], steps: maceDifferences(maceSteps3[:])},
	{shift: 3, mask: 3, moves: maceMoves2[:], steps: maceDifferences(maceSteps2[:])},
	{shift: 5, mask: 7, moves: maceMoves3[:], steps: maceDifferences(maceSteps3[:])},
}

// maceDifferences adds the differences for the second half of the codes.
//
// Parameters:
//   - steps: the differences for the first half of the codes.
func maceDifferences[T [2]int16 | [4]int16](steps []T) (table [128][8]int16) {
	for i, row := range steps {
		n := len(row)
		for j := range n {
			v := row[j]
			table[i][j], table[i][2*n-1-j] = v, -1-v
		}
	}
	return table
}

// mace decodes MACE. The decoder calculates the same samples as the software of the Macintosh.
type mace struct {
	decoder
	channels [2]maceChannel
	block    int                                           // The number of bytes that a channel has together.
	samples  int                                           // The number of samples for each byte.
	run      func(c *maceChannel, out []int16, codes byte) // Decodes a byte.
}

// maceChannel is the state of a channel.
type maceChannel struct {
	index    int16 // The index of the step, multiplied by 16.
	level    int32 // The part of the last sample that is in the next one.
	factor   int32 // The size of this part. MACE 6 changes it.
	previous [2]int32
}

// maceFactory returns the function that makes a decoder for MACE.
//
// Parameters:
//   - block: the number of bytes that a channel has together.
//   - ratio: the number of output samples for each code.
//   - run: the function that decodes a byte.
func maceFactory(block, ratio int, run func(c *maceChannel, out []int16, codes byte)) func(*avcodec.Parameters,
	*avutil.Options) (avcodec.Decoder, error) {
	return func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
		if n := stream.Layout.Channels; n < 1 || n > 2 {
			return nil, audiodec.ErrChannels
		}
		d := &mace{decoder: newDecoder(stream, avutil.SampleS16Planar), block: block, samples: 3 * ratio, run: run}
		d.decode = d.packet
		return d, nil
	}
}

// packet decodes a packet.
//
// Parameters:
//   - data: the packet.
func (d *mace) packet(data []byte) (used int, err error) {
	channels := d.Channels()
	blocks := len(data) / (channels * d.block)
	if blocks == 0 {
		return 0, audiodec.ErrPacket
	}
	for i, out := range audiodec.Planes[int16](d.NewFrame(blocks * d.block * d.samples)) {
		c := &d.channels[i]
		for pos := i * d.block; pos < blocks*channels*d.block; pos += channels * d.block {
			for _, codes := range data[pos:][:d.block] {
				d.run(c, out[:d.samples], codes)
				out = out[d.samples:]
			}
		}
	}
	return blocks * channels * d.block, nil
}

// difference returns the difference for a code and changes the index.
//
// Parameters:
//   - t: the table for the code.
//   - codes: the byte that contains the code.
func (c *maceChannel) difference(t *maceTable, codes byte) int32 {
	code := codes >> t.shift & t.mask
	v := t.steps[c.index>>4&127][code]
	c.index = max(c.index+t.moves[code]-c.index>>5, 0)
	return int32(v)
}

// maceClip limits a sample. The lowest sample is not the usual one: the software of the Macintosh does the same.
//
// Parameters:
//   - v: the sample.
func maceClip(v int32) int32 {
	if v < -1<<15 {
		return -1<<15 + 1
	}
	return min(v, 1<<15-1)
}

// maceSample returns a sample that has the same byte two times, because the Macintosh had an output with 8 bits.
//
// Parameters:
//   - v: the sample. Only the high byte has an effect.
func maceSample(v int32) int16 { return int16(v&0xff00 | v>>8&0xff) }

// decode3 decodes a byte of MACE 3.
//
// Parameters:
//   - out: the three samples.
//   - codes: the byte.
func (c *maceChannel) decode3(out []int16, codes byte) {
	for i := range maceTables {
		v := maceClip(c.difference(&maceTables[i], codes) + c.level)
		c.level = v - v>>3
		out[i] = maceSample(v)
	}
}

// decode6 decodes a byte of MACE 6. Each code gives two samples: the decoder interpolates between the last values.
//
// Parameters:
//   - out: the six samples.
//   - codes: the byte.
func (c *maceChannel) decode6(out []int16, codes byte) {
	for i := range 3 {
		v := c.difference(&maceTables[2-i], codes)
		last, older := c.previous[0], c.previous[1]
		if last^v >= 0 {
			c.factor = min(c.factor+506, 1<<15-1)
		} else {
			c.factor = maceClip(c.factor - 314)
		}
		v = maceClip(v + c.level)
		c.level = v * c.factor >> 15
		v >>= 1
		change := (older - v) >> 2
		out[2*i], out[2*i+1] = maceSample(last+older-change), maceSample(last+v+change)
		c.previous = [2]int32{v, last}
	}
}
