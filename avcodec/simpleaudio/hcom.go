// HCOM audio decoder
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

// Ported to Go from libavcodec/hcom.c in FFmpeg 9.1.

package simpleaudio

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

// hcomHeader is the number of bytes in the extradata before the nodes. One more byte, the first sample, is after the nodes.
const hcomHeader = 6

func init() {
	audiodec.Register(audiodec.Codec{Name: "hcom", LongName: "HCOM Audio", New: newHCOM})
}

// hcomNode is a node of the code tree. If the first number is negative, the node is a leaf, and the second number is its value.
// If not, the numbers are the next nodes for the bits 0 and 1.
type hcomNode [2]int16

// hcom decodes HCOM, a format of the Macintosh. The codes are Huffman codes for samples or for the differences between samples.
type hcom struct {
	decoder
	nodes       []hcomNode
	node        int16 // The present node. A code can continue in the next packet.
	differences bool  // The values are differences.
	last        uint8
	samples     []byte
}

// newHCOM makes a decoder for HCOM.
//
// Parameters:
//   - stream: the format of the stream. The extradata contains the code tree.
func newHCOM(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	if stream.Layout.Channels != 1 {
		return nil, audiodec.ErrChannels
	}
	header := stream.Extradata
	if len(header) <= hcomHeader+1 {
		return nil, audiodec.ErrHeader
	}
	d := &hcom{decoder: newDecoder(stream, avutil.SampleU8), nodes: make([]hcomNode, binary.BigEndian.Uint16(header))}
	if len(d.nodes) == 0 || len(header) < 4*len(d.nodes)+hcomHeader+1 {
		return nil, audiodec.ErrHeader
	}
	for i := range d.nodes {
		n := hcomNode{int16(binary.BigEndian.Uint16(header[hcomHeader+4*i:])), int16(binary.BigEndian.Uint16(header[hcomHeader+4*i+2:]))}
		if n[0] >= 0 && (n[1] < 0 || int(max(n[0], n[1])) >= len(d.nodes)) {
			return nil, audiodec.ErrHeader
		}
		d.nodes[i] = n
	}
	if d.nodes[0][0] < 0 {
		return nil, audiodec.ErrHeader
	}
	d.differences, d.last = binary.BigEndian.Uint32(header[2:]) != 0, header[len(header)-1]
	d.decode = audiodec.Whole(d.packet)
	return d, nil
}

// packet decodes a packet.
//
// Parameters:
//   - data: the packet.
func (d *hcom) packet(data []byte) error {
	if len(data) > math.MaxInt16 {
		return audiodec.ErrPacket
	}
	d.samples = d.samples[:0]
	node, last := d.nodes[d.node], d.last
	for _, bits := range data {
		for range 8 {
			d.node = node[bits>>7]
			bits <<= 1
			if node = d.nodes[d.node]; node[0] < 0 {
				if !d.differences {
					last = 0
				}
				last += uint8(node[1])
				d.samples = append(d.samples, last)
				d.node, node = 0, d.nodes[0]
			}
		}
	}
	d.last = last
	copy(d.NewFrame(len(d.samples)).Data[0], d.samples)
	return nil
}
