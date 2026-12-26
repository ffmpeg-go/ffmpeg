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

package opus

import (
	"encoding/binary"
	"math/rand/v2"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

// syntheticStream makes packets with random contents. All bytes are correct for the decoder.
type syntheticStream struct {
	*rand.Rand
	streams     int
	first, last int // The range of the configurations. Refer to frameDuration.
}

// openSynthetic returns a stream and its parameters.
//
// Parameters:
//   - seed: the start value of the random numbers.
//   - channels: the number of channels: 1, 2, 3, 6 or 8.
//   - gain: the gain in the header.
//   - first, last: the range of the configurations.
func openSynthetic(seed uint64, channels, gain, first, last int) (*syntheticStream, *avcodec.Parameters) {
	header := append([]byte("OpusHead\x01"), byte(channels))
	header = binary.LittleEndian.AppendUint16(header, 312)
	header = binary.LittleEndian.AppendUint32(header, SampleRate)
	header = binary.LittleEndian.AppendUint16(header, uint16(gain))
	s := &syntheticStream{Rand: rand.New(rand.NewPCG(seed, 1)), streams: 1, first: first, last: last}
	switch channels {
	case 1, 2:
		header = append(header, 0)
	case 3:
		header, s.streams = append(header, 1, 2, 1, 0, 2, 1), 2
	case 6:
		header, s.streams = append(header, 1, 4, 2, 0, 4, 1, 2, 3, 5), 4
	case 8:
		header, s.streams = append(header, 1, 5, 3, 0, 6, 1, 2, 3, 4, 5, 7), 5
	}
	return s, &avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.Opus, Extradata: header}
}

// packet returns a packet.
func (s *syntheticStream) packet() []byte {
	config, code := s.first+s.IntN(s.last-s.first+1), s.IntN(4)
	if config < 12 && config&3 >= 2 {
		code = 0 // The largest duration of a packet is 120 ms.
	}
	var packet []byte
	for i := range s.streams {
		packet = append(packet, s.part(byte(config<<3|s.IntN(2)<<2|code), i < s.streams-1)...)
	}
	return packet
}

// part returns the packet of one stream.
//
// Parameters:
//   - first: the first byte. It contains the configuration.
//   - hasSize: the header contains the size of the last frame.
func (s *syntheticStream) part(first byte, hasSize bool) []byte {
	code, packet, padding := first&3, []byte{first}, 0
	sizes := []int{s.size()}
	switch code {
	case 1:
		sizes = append(sizes, sizes[0])
	case 2:
		sizes = append(sizes, s.size())
	case 3:
		flags := byte(2)
		if s.IntN(2) == 0 {
			flags |= 0x40
			padding = 5
		}
		if s.IntN(2) == 0 {
			flags |= 0x80
			sizes = append(sizes, s.size())
			code = 2
		} else {
			sizes = append(sizes, sizes[0])
		}
		if packet = append(packet, flags); padding > 0 {
			packet = append(packet, byte(padding))
		}
	}
	if code == 2 {
		packet = appendSize(packet, sizes[0])
	}
	if hasSize {
		packet = appendSize(packet, sizes[len(sizes)-1])
	}
	for _, size := range sizes {
		packet = append(packet, s.frame(size)...)
	}
	return append(packet, make([]byte, padding)...)
}

// size returns the size of a frame. Very small sizes are frequent.
func (s *syntheticStream) size() int { return []int{0, 1, 3, 20, 60, 120, 250, 300, 600}[s.IntN(9)] }

// frame returns the bytes of a frame.
//
// Parameters:
//   - size: the number of bytes.
func (s *syntheticStream) frame(size int) []byte {
	if kind := s.IntN(8); kind < 2 {
		return slices.Repeat([]byte{byte(-kind)}, size)
	}
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(s.Uint32())
	}
	return data
}

// appendSize adds the size of a frame to a packet.
//
// Parameters:
//   - packet: the packet.
//   - size: the size.
func appendSize(packet []byte, size int) []byte {
	if size < 252 {
		return append(packet, byte(size))
	}
	return append(packet, byte(252+size&3), byte((size-252)>>2))
}
