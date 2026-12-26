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

package ac3

import (
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// testStream describes a stream with random audio.
type testStream struct {
	name         string
	isEnhanced   bool
	mode         Mode
	hasLow       bool
	hasDependent bool // Each frame has a dependent frame with two more channels.
	blocks       int  // The code of the number of blocks in E-AC-3.
	version      int
}

// testStreams has the two codecs with different channels. The checksums in the tests have the same order.
var testStreams = []testStream{
	{name: "AC-3 stereo", mode: ModeStereo, version: 8},
	{name: "AC-3 5.1", mode: Mode3F2R, hasLow: true, version: 8},
	{name: "AC-3 dual mono", mode: ModeDualMono, version: 8},
	{name: "AC-3 low rate", mode: Mode3F1R, version: 9},
	{name: "AC-3 with mix levels", mode: Mode2F2R, version: 6},
	{name: "E-AC-3 stereo", isEnhanced: true, mode: ModeStereo, blocks: 3, version: 16},
	{name: "E-AC-3 5.1", isEnhanced: true, mode: Mode3F2R, hasLow: true, blocks: 3, version: 16},
	{name: "E-AC-3 7.1", isEnhanced: true, mode: Mode3F2R, hasLow: true, hasDependent: true, blocks: 3, version: 16},
	{name: "E-AC-3 short frames", isEnhanced: true, mode: Mode3F, blocks: 1, version: 16},
}

// writeStart writes the start of a frame. The bits after it can have all values.
//
// Parameters:
//   - w: the output.
//   - isDependent: true for the dependent frame.
//
// The result is the size of the frame.
func (s *testStream) writeStart(w *bitio.Writer, isDependent bool) (size int) {
	w.Bits(16, 0x0B77)
	if !s.isEnhanced {
		const sizeCode = 36 // 640 kbit/s
		w.Bits(16, 0)
		w.Bits(8, sizeCode)
		w.Bits(5, uint32(s.version))
		w.Bits(3, 0)
		w.Bits(3, uint32(s.mode))
		return 2 * int(frameSizes[sizeCode][0])
	}
	size = 3000
	w.Bits(2, uint32(map[bool]FrameType{false: Independent, true: Dependent}[isDependent]))
	w.Bits(3, 0)
	w.Bits(11, uint32(size/2-1))
	w.Bits(2, 0)
	w.Bits(2, uint32(s.blocks))
	if isDependent {
		w.Bits(3, uint32(ModeStereo))
		w.Flag(false)
	} else {
		w.Bits(3, uint32(s.mode))
		w.Flag(s.hasLow)
	}
	w.Bits(5, uint32(s.version))
	if isDependent {
		w.Bits(6, 31<<1) // The level of the dialog.
		w.Flag(true)
		w.Bits(16, 1<<9) // The channels at the back.
	}
	return size
}

// search finds random bits for one frame that the decoder accepts.
type search struct {
	*decoder[float32, float32]
	random *rand.Rand
	frame  []byte
	// states has the state of the decoder before the header, and then before each block.
	states []state[float32, float32]
}

// change replaces the bits after a position with random bits.
//
// Parameters:
//   - first: the first bit.
func (s *search) change(first int) {
	mask := byte(0xFF >> (first % 8))
	s.frame[first/8] = s.frame[first/8]&^mask | byte(s.random.IntN(256))&mask
	for i := first/8 + 1; i < len(s.frame); i++ {
		s.frame[i] = byte(s.random.IntN(256))
	}
}

// read reads the frame from the last state. It returns the position of the first error, or -1.
func (s *search) read() (position int) {
	d := s.decoder
	d.state = s.states[len(s.states)-1]
	if len(s.states) == 1 {
		if d.readFrameHeader(s.frame) != nil || d.setOutputFormat(true) != nil {
			return d.bits.Position()
		}
		base := d.firstBuffer()
		for i := range d.targets {
			d.targets[i] = d.lastBlock[base+i][:]
		}
		s.states = append(s.states, d.state)
	}
	for block := len(s.states) - 2; block < d.header.Blocks; block++ {
		start := d.bits.Position()
		if d.decodeBlock(block, d.firstBuffer()) != nil {
			return min(d.bits.Position(), 8*len(s.frame))
		}
		if d.bits.Position() > 8*len(s.frame)*(block+1)/d.header.Blocks {
			return start + 1 // The block uses too many bits, and the next blocks need them.
		}
		s.states = append(s.states, d.state)
	}
	return -1
}

// run changes the bits before an error until there is no error.
//
// Parameters:
//   - start: the first bit that can change.
func (s *search) run(start int) {
	s.states = append(s.states[:0], s.state)
	s.change(start)
	for tries := 0; ; tries++ {
		position := s.read()
		if position < 0 {
			return
		}
		// The cause of an error is usually near its position. If this does not help, the function goes back further.
		first := max(position-1-s.random.IntN(16<<(tries/64%8)), start)
		for len(s.states) > 1 && s.states[len(s.states)-1].bits.Position() > first {
			s.states = s.states[:len(s.states)-1]
		}
		s.change(first)
	}
}

// frames makes frames with random audio. Most random frames are not correct, thus the function searches for correct ones.
//
// Parameters:
//   - count: the number of frames. A dependent frame is in the same packet as the frame before it.
func (s *testStream) frames(count int) (packets [][]byte) {
	r := rand.New(rand.NewPCG(uint64(len(s.name)), uint64(s.mode)))
	codec, err := newDecoder[float32, float32](&avcodec.Parameters{}, avutil.NewOptions(nil))
	if err != nil {
		panic(err)
	}
	d := codec.(*decoder[float32, float32])
	kinds := []bool{false}
	if s.hasDependent {
		kinds = append(kinds, true)
	}
	for range count {
		var packet []byte
		for _, isDependent := range kinds {
			w := bitio.NewWriter(nil)
			size := s.writeStart(&w, isDependent)
			start := w.Len()
			w.Align()
			frame := append(w.Bytes(), make([]byte, size)...)[:size]
			search := search{decoder: d, random: r, frame: frame}
			search.run(start)
			if !s.isEnhanced {
				sign(frame[2:4], frame[4:size*5/8&^1])
			}
			sign(frame[size-2:], frame[2:size-2])
			packet = append(packet, frame...)
		}
		packets = append(packets, packet)
	}
	return packets
}

// sign calculates a check.
//
// Parameters:
//   - dst: the two bytes for the check. They are after the data or before it.
//   - data: the data.
func sign(dst, data []byte) {
	sum := crc.ANSI16.Update(0, data)
	dst[0], dst[1] = byte(sum>>8), byte(sum)
}
