// Westwood SNDx codecs
// Copyright (c) 2005 Konstantin Shishkov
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

// Ported to Go from libavcodec/ws-snd1.c in FFmpeg 9.1.

package simpleaudio

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

// westwoodSteps contains the differences for codes with 4 bits.
var westwoodSteps = [16]int32{-9, -8, -6, -5, -4, -3, -2, -1, 0, 1, 2, 3, 4, 5, 6, 8}

// westwoodHeader is the number of bytes before the runs of a packet: the size of the output and the size of the data.
const westwoodHeader = 4

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "ws_snd1", ID: "westwood_snd1", LongName: "Westwood Audio (SND1)", ChannelsFromData: true, New: newWestwood,
	})
}

// westwood decodes Westwood SND1. A packet does not use data from other packets.
type westwood struct{ decoder }

// newWestwood makes a decoder for Westwood SND1.
//
// Parameters:
//   - stream: the format of the stream.
func newWestwood(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &westwood{newDecoder(stream, avutil.SampleU8)}
	d.Stream.Layout = avutil.DefaultLayout(1)
	d.decode = audiodec.Whole(d.packet)
	return d, nil
}

// packet decodes a packet.
//
// Parameters:
//   - data: the packet.
func (d *westwood) packet(data []byte) error {
	if len(data) < westwoodHeader {
		return audiodec.ErrPacket
	}
	size, compressed := int(binary.LittleEndian.Uint16(data)), int(binary.LittleEndian.Uint16(data[2:]))
	if size == 0 || compressed > len(data) {
		return audiodec.ErrPacket
	}
	frame := d.NewFrame(size)
	out, data := frame.Data[0], data[westwoodHeader:]
	if size == compressed {
		clear(out[copy(out, data):])
		return nil
	}
	frame.Samples = westwoodRuns(out, data)
	frame.Data[0] = out[:frame.Samples]
	return nil
}

// westwoodRuns decodes the runs of a packet. The first two bits of a run are its type. It returns the number of samples. The
// function stops before a run that is too long for the input or for the output.
//
// Parameters:
//   - out: the output.
//   - data: the runs.
func westwoodRuns(out, data []byte) int {
	used, last := 0, int32(128)
	// add adds a difference to the last sample.
	add := func(difference int32) {
		last = clip8(last + difference)
		out[used] = uint8(last)
		used++
	}
	for used < len(out) && len(data) > 0 {
		kind, count := data[0]>>6, int(data[0]&63)+1
		difference := kind == 2 && count > 32 // The run is one sample, and its byte contains the difference.
		size, samples := count, count
		switch {
		case kind == 0:
			samples = 4 * count
		case kind == 1:
			samples = 2 * count
		case difference:
			size, samples = 0, 1
		case kind == 3:
			size = 0
		}
		if samples > len(out)-used || size > len(data)-1 {
			break
		}
		codes := data[1 : 1+size]
		switch {
		case kind == 0:
			for _, c := range codes {
				for range 4 {
					add(int32(c&3) - 2)
					c >>= 2
				}
			}
		case kind == 1:
			for _, c := range codes {
				add(westwoodSteps[c&15])
				add(westwoodSteps[c>>4])
			}
		case difference:
			add(int32(int8(data[0]<<3)) >> 3)
		case kind == 2:
			used += copy(out[used:], codes)
			last = int32(codes[count-1])
		default:
			for range samples {
				out[used] = uint8(last)
				used++
			}
		}
		data = data[1+size:]
	}
	return used
}
