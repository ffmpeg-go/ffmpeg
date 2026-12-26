// LPCM codec for PCM formats found in DVD-Audio streams
// Copyright (c) 2026 Kacper Michajłow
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

// Ported to Go from libavcodec/pcm-dvda.c in FFmpeg 9.1.

package discpcm

import (
	"encoding/binary"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

// The positions of the fields in the header of a DVD-Audio packet.
const (
	dvdaLength     = 2 // The number of bytes of the header after this one.
	dvdaBits       = 6 // The number of bits in a sample, for each group. A group with the code 15 does not exist.
	dvdaRate       = 7
	dvdaAssignment = 9
	dvdaHeader     = 11 // The minimum size of the header.
)

const (
	dvdaAbsent = 15 // The code for a group that does not exist.
)

// dvdaAssignments contains the channels for each code: the number of channels in each of the two groups, and the channels.
var dvdaAssignments = [21]struct {
	groups   [2]int
	channels []avutil.Channel
}{
	0:  {[2]int{1, 0}, dvdaList("C")},
	1:  {[2]int{2, 0}, dvdaList("LR")},
	2:  {[2]int{2, 1}, dvdaList("LRS")},
	3:  {[2]int{2, 2}, dvdaList("LRlr")},
	4:  {[2]int{2, 1}, dvdaList("LRF")},
	5:  {[2]int{2, 2}, dvdaList("LRFS")},
	6:  {[2]int{2, 3}, dvdaList("LRFlr")},
	7:  {[2]int{2, 1}, dvdaList("LRC")},
	8:  {[2]int{2, 2}, dvdaList("LRCS")},
	9:  {[2]int{2, 3}, dvdaList("LRClr")},
	10: {[2]int{2, 2}, dvdaList("LRCF")},
	11: {[2]int{2, 3}, dvdaList("LRCFS")},
	12: {[2]int{2, 4}, dvdaList("LRCFlr")},
	13: {[2]int{3, 1}, dvdaList("LRCS")},
	14: {[2]int{3, 2}, dvdaList("LRClr")},
	15: {[2]int{3, 1}, dvdaList("LRCF")},
	16: {[2]int{3, 2}, dvdaList("LRCFS")},
	17: {[2]int{3, 3}, dvdaList("LRCFlr")},
	18: {[2]int{4, 1}, dvdaList("LRlrF")},
	19: {[2]int{4, 1}, dvdaList("LRlrC")},
	20: {[2]int{4, 2}, dvdaList("LRlrCF")},
}

// dvdaList returns a list of channels.
//
// Parameters:
//   - names: a letter for each channel. The letters L, R, C, F and S are the left, right, center, low-frequency and back center
//     channels. The letters l and r are the back channels.
func dvdaList(names string) []avutil.Channel {
	channels := make([]avutil.Channel, len(names))
	for i, name := range names {
		channels[i] = map[rune]avutil.Channel{
			'L': 0, 'R': 1, 'C': 2, 'F': 3, 'l': 4, 'r': 5, 'S': 8,
		}[name]
	}
	return channels
}

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "pcm_dvda", LongName: "PCM signed 16|20|24-bit big-endian for DVD-Audio media", ChannelsFromData: true,
		New: func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
			return &dvda{decoder: newDecoder(stream)}, nil
		},
	})
}

// dvda decodes the samples of DVD-Audio. The channels are in one or two groups, which can have different sample formats.
type dvda struct {
	decoder
	header [3]byte // The fields of the last header that contain the format.
	block  int     // The number of bytes for two samples of all channels. Zero if there is no format.
	groups [2]dvdaGroup
}

// dvdaGroup is a group of channels.
type dvdaGroup struct {
	bits  int   // The number of bits in a sample.
	order []int // The position in the output for each channel.
}

// Decode implements [avcodec.Decoder].
func (d *dvda) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.packet))
}

// packet decodes a packet. If the packet has no full block, there is no frame.
//
// Parameters:
//   - data: the packet.
func (d *dvda) packet(data []byte) error {
	if len(data) < dvdaHeader {
		return audiodec.ErrPacket
	}
	start := dvdaLength + 1 + int(data[dvdaLength])
	if start < dvdaHeader || start > len(data) {
		return audiodec.ErrPacket
	}
	if header := [3]byte{data[dvdaBits], data[dvdaRate], data[dvdaAssignment]}; d.block == 0 || header != d.header {
		d.block = 0
		if err := d.setHeader(header[0], header[1], int(header[2]&31)); err != nil {
			return err
		}
		d.header = header
	}
	data = data[start:]
	blocks := len(data) / d.block
	if blocks == 0 {
		return nil
	}
	if out := d.NewFrame(2 * blocks).Data[0]; d.Stream.SampleFormat == avutil.SampleS16 {
		dvdaBlocks(d, avutil.View[int16](out), data, 0)
	} else {
		dvdaBlocks(d, avutil.View[int32](out), data, 16)
	}
	return nil
}

// setHeader changes the format.
//
// Parameters:
//   - bitCodes: the codes for the number of bits, for the first group in the high bits.
//   - rateCodes: the codes for the sample rate, for the first group in the high bits.
//   - code: the index in the table of channels.
func (d *dvda) setHeader(bitCodes, rateCodes byte, code int) error {
	if code >= len(dvdaAssignments) {
		return audiodec.ErrPacket
	}
	assignment := dvdaAssignments[code]
	if bitCodes&15 == dvdaAbsent || rateCodes&15 == dvdaAbsent {
		assignment.groups[1] = 0
	}
	channels := assignment.channels[:assignment.groups[0]+assignment.groups[1]]
	mask, depth, rate, block := uint64(0), 0, 0, 0
	for _, c := range channels {
		mask |= 1 << c
	}
	for i, count := range assignment.groups {
		if count == 0 {
			continue
		}
		shift := 4 - 4*i
		bitCode, rateCode := int(bitCodes>>shift&15), int(rateCodes>>shift&15)
		if bitCode > 2 || rateCode&7 > 2 {
			return audiodec.ErrPacket
		}
		group := dvdaGroup{bits: 16 + 4*bitCode}
		groupRate := 48000 << rateCode
		if rateCode&8 != 0 {
			groupRate = 44100 << (rateCode & 7)
		}
		if group.bits == 20 || (i == 1 && groupRate != rate) {
			return avutil.ErrUnsupported
		}
		for _, c := range channels[i*assignment.groups[0]:][:count] {
			group.order = append(group.order, bits.OnesCount64(mask&(1<<c-1)))
		}
		depth, rate, block = max(depth, group.bits), groupRate, block+2*count*group.bits/8
		d.groups[i] = group
	}
	if assignment.groups[1] == 0 {
		d.groups[1] = dvdaGroup{}
	}
	d.setFormat(avutil.LayoutFromMask(mask), rate, depth)
	d.block = block
	return nil
}

// dvdaBlocks reads blocks. A block has two samples of all channels. The second group is first. A group has the high 16 bits of all
// samples, and then the low 8 bits if there are 24 bits.
//
// Parameters:
//   - d: the decoder.
//   - out: the output.
//   - data: the blocks.
//   - shift: the position of the high 16 bits in an output sample.
func dvdaBlocks[T int16 | int32](d *dvda, out []T, data []byte, shift int) {
	channels, pos := d.Channels(), 0
	for ; len(out) > 0; out = out[2*channels:] {
		for i := len(d.groups) - 1; i >= 0; i-- {
			group := &d.groups[i]
			for sample := range 2 {
				for _, position := range group.order {
					out[sample*channels+position] = T(int32(int16(binary.BigEndian.Uint16(data[pos:]))) << shift)
					pos += 2
				}
			}
			if group.bits != 24 {
				continue
			}
			for sample := range 2 {
				for _, position := range group.order {
					out[sample*channels+position] |= T(int32(data[pos]) << 8)
					pos++
				}
			}
		}
	}
}
