// Smacker decoder
// Copyright (c) 2006 Konstantin Shishkov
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

// Ported to Go from libavcodec/smacker.c in FFmpeg 9.1.

package simpleaudio

import (
	"encoding/binary"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	smackerSizeBytes = 4       // The number of bytes before the bits. They are the size of the output.
	smackerMaxSize   = 1 << 24 // The maximum size of the output of a packet.
	smackerIndexBits = 9       // The number of bits in an index of a code table.
	smackerMaxLength = 27      // The maximum length of a code.
	smackerMaxCodes  = 256     // The maximum number of codes in a tree.
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "smackaud", ID: "smackaudio", LongName: "Smacker audio", New: newSmacker})
}

// smacker decodes Smacker audio. The codes are the differences between the samples. They are Huffman codes, and each packet has
// its own code trees. A sample with 16 bits has one code for each byte.
type smacker struct {
	decoder
	codes []bitio.Code
}

// smackerTree reads the codes of one tree.
type smackerTree struct {
	table *bitio.VLC // The table for the codes. It is nil if there is only one value.
	value uint32     // The only value.
}

// newSmacker makes a decoder for Smacker audio.
//
// Parameters:
//   - stream: the format of the stream.
func newSmacker(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	if n := stream.Layout.Channels; n < 1 || n > 2 {
		return nil, audiodec.ErrChannels
	}
	samples := avutil.SampleS16
	if stream.BitsPerCodedSample == 8 {
		samples = avutil.SampleU8
	}
	d := &smacker{decoder: newDecoder(stream, samples)}
	d.Stream.Layout = avutil.DefaultLayout(stream.Layout.Channels)
	d.decode = d.packet
	return d, nil
}

// packet decodes a packet.
//
// Parameters:
//   - data: the packet.
func (d *smacker) packet(data []byte) (used int, err error) {
	if len(data) <= smackerSizeBytes {
		return 0, audiodec.ErrPacket
	}
	size := int(binary.LittleEndian.Uint32(data))
	if size > smackerMaxSize {
		return 0, audiodec.ErrPacket
	}
	r := bitio.NewLittleReader(data[smackerSizeBytes:])
	if !r.Flag() {
		return 1, nil // There is no sound. FFmpeg also continues with the next byte.
	}
	channels, wide := d.Channels(), d.Stream.SampleFormat == avutil.SampleS16
	if r.Flag() != (channels == 2) || r.Flag() != wide {
		return 0, audiodec.ErrPacket
	}
	bytes := 1
	if wide {
		bytes = 2
	}
	if size == 0 || size%(channels*bytes) != 0 {
		return 0, audiodec.ErrPacket
	}
	var trees [4]smackerTree
	for i := range channels * bytes {
		r.Skip(1)
		if trees[i], err = d.tree(&r); err != nil {
			return 0, err
		}
		r.Skip(1)
	}
	if r.Left() < 8*channels*bytes {
		return 0, audiodec.ErrPacket
	}
	out := d.NewFrame(size / (channels * bytes)).Data[0]
	complete := false
	if wide {
		complete = smackerSamples16(avutil.View[int16](out), &r, &trees, channels)
	} else {
		complete = smackerSamples8(out, &r, &trees, channels)
	}
	if !complete {
		return 0, audiodec.ErrPacket
	}
	return len(data), nil
}

// smackerSamples8 decodes samples with 8 bits. It returns false if the packet is too short.
//
// Parameters:
//   - out: the output.
//   - r: the packet.
//   - trees: the tree of each channel.
//   - channels: the number of channels.
func smackerSamples8(out []uint8, r *bitio.LittleReader, trees *[4]smackerTree, channels int) bool {
	var last [2]uint8
	for i := range channels {
		last[channels-1-i] = uint8(r.Bits(8))
	}
	copy(out, last[:channels])
	for i := channels; i < len(out); i++ {
		if r.Left() < 0 {
			return false
		}
		channel := i & (channels - 1)
		last[channel] += uint8(trees[channel].read(r))
		out[i] = last[channel]
	}
	return true
}

// smackerSamples16 decodes samples with 16 bits. It returns false if the packet is too short.
//
// Parameters:
//   - out: the output.
//   - r: the packet.
//   - trees: the trees of each channel, for the low byte and for the high byte.
//   - channels: the number of channels.
func smackerSamples16(out []int16, r *bitio.LittleReader, trees *[4]smackerTree, channels int) bool {
	var last [2]int16
	for i := range channels {
		last[channels-1-i] = int16(bits.ReverseBytes16(uint16(r.Bits(16))))
	}
	copy(out, last[:channels])
	for i := channels; i < len(out); i++ {
		if r.Left() < 0 {
			return false
		}
		channel := i & (channels - 1)
		low := trees[2*channel].read(r)
		last[channel] += int16(low + trees[2*channel+1].read(r)<<8)
		out[i] = last[channel]
	}
	return true
}

// read reads a code and returns its value.
//
// Parameters:
//   - r: the packet.
func (t *smackerTree) read(r *bitio.LittleReader) uint32 {
	if t.table == nil {
		return t.value
	}
	return uint32(r.VLC(t.table))
}

// tree reads a tree.
//
// Parameters:
//   - r: the packet.
func (d *smacker) tree(r *bitio.LittleReader) (t smackerTree, err error) {
	d.codes = d.codes[:0]
	if err = d.branch(r, 0, 0); err != nil {
		return t, err
	}
	if len(d.codes) == 1 {
		t.value = uint32(d.codes[0].Symbol)
		return t, nil
	}
	t.table, err = bitio.NewLittleVLC(smackerIndexBits, d.codes)
	return t, err
}

// branch reads a part of a tree and adds its codes to the list. The bit 1 is a node with two branches. The bit 0 is a leaf, and
// its value follows.
//
// Parameters:
//   - r: the packet.
//   - code: the bits of the code before this branch, with the first bit as the lowest one.
//   - length: the number of these bits.
func (d *smacker) branch(r *bitio.LittleReader, code uint32, length int) error {
	if length > smackerMaxLength {
		return audiodec.ErrPacket
	}
	if r.Flag() {
		if err := d.branch(r, code, length+1); err != nil {
			return err
		}
		return d.branch(r, code|1<<length, length+1)
	}
	if len(d.codes) >= smackerMaxCodes || r.Left() < 8 {
		return audiodec.ErrPacket
	}
	d.codes = append(d.codes, bitio.Code{Bits: code, Length: length, Symbol: int32(r.Bits(8))})
	return nil
}
