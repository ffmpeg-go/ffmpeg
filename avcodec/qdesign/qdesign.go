// Part that the QDesign Music decoders have in common
//
// Copyright (c) 2003 Ewald Snel
// Copyright (c) 2005 Benjamin Larsson
// Copyright (c) 2005 Alex Beregszaszi
// Copyright (c) 2005 Roberto Togni
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavcodec/qdm2.c and libavcodec/qdmc.c in FFmpeg 9.1.

// Package qdesign contains the decoders for the QDesign Music codec, versions 1 (QDMC) and 2 (QDM2). QuickTime files contain
// these formats.
//
// The signal is the sum of tones and noise. The decoders add the tones to a spectrum, and an inverse transform makes the
// samples. Version 2 also has frequency bands, for which it uses the synthesis filter of MPEG Audio.
package qdesign

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	headerSize     = 36      // The number of bytes that a decoder reads after the tag.
	smallestHeader = 48      // The smallest size of the data of a QuickTime file.
	maxBlock       = 1 << 28 // The limit of the size of a block.
	noiseFactor    = 214013  // The two numbers of the random generator.
	noiseOffset    = 2531011
	circle         = 512 // The number of phases in a full circle.
	quarter        = circle / 4
)

func init() {
	audiodec.Register(
		audiodec.Codec{Name: "qdmc", LongName: "QDesign Music Codec 1", New: newDecoder1, ChannelsFromData: true},
		audiodec.Codec{Name: "qdm2", LongName: "QDesign Music Codec 2", New: newDecoder2, ChannelsFromData: true},
	)
}

// header contains the parameters of a stream.
type header struct {
	channels, sampleRate, bitRate int
	groupSize                     int // The number of samples for each channel in a frame of version 2.
	spectrumSize                  int // The number of frequencies in the spectrum.
	blockSize                     int // The number of bytes in a frame.
}

// readHeader finds the parameters in the data of a QuickTime file.
//
// Parameters:
//   - data: the data.
//   - tag: the name of the codec in the data.
func readHeader(data []byte, tag string) (h header, err error) {
	i := bytes.Index(data, []byte("frma"+tag))
	if i < 0 || len(data) < max(i+8+headerSize, smallestHeader) {
		return h, audiodec.ErrHeader
	}
	data = data[i+8:]
	// value returns one of the 32-bit numbers.
	value := func(i int) int { return int(int32(binary.BigEndian.Uint32(data[4*i:]))) }
	if value(0) > len(data)-4 || string(data[4:8]) != "QDCA" {
		return h, audiodec.ErrHeader
	}
	h = header{value(3), value(4), int(uint32(value(5))), value(6), value(7), value(8)}
	switch {
	case h.channels != 1 && h.channels != 2, h.sampleRate <= 0, h.blockSize <= 0 || h.blockSize >= maxBlock:
		return h, audiodec.ErrHeader
	case h.spectrumSize != 64 && h.spectrumSize != 128 && h.spectrumSize != 256:
		return h, avutil.ErrUnsupported
	}
	return h, nil
}

// base returns the common part of a decoder for a stream.
//
// Parameters:
//   - stream: the format of the stream.
func (h *header) base(stream *avcodec.Parameters) audiodec.Base {
	b := audiodec.NewBase(stream, avutil.SampleS16)
	b.Stream.Layout, b.Stream.SampleRate = avutil.DefaultLayout(h.channels), h.sampleRate
	b.Stream.BitRate = int64(h.bitRate)
	return b
}

// source reads the bits of a packet. As in FFmpeg, its position does not go past the end by more than 8 bits.
type source struct {
	bitio.LittleReader
	size int // The number of bits.
}

// newSource makes a source.
//
// Parameters:
//   - data: the data. It can continue after the end of the packet.
//   - size: the number of bytes in the packet.
func newSource(data []byte, size int) source { return source{bitio.NewLittleReader(data), 8 * size} }

// left returns the number of bits that remain. It is negative if the decoder read too many bits.
func (s *source) left() int { return s.size - s.Position() }

// bits reads an unsigned number.
//
// Parameters:
//   - n: the number of bits, from 0 to 32.
func (s *source) bits(n int) int {
	v := s.LittleReader.Bits(n)
	s.limit()
	return int(v)
}

// flag reads one bit.
func (s *source) flag() bool { return s.bits(1) != 0 }

// limit moves the position back if it is too far after the end.
func (s *source) limit() {
	if s.Position() > s.size+8 {
		s.SetPosition(s.size + 8)
	}
}

// code reads a variable-length code. A special code shows that a number of 1 to 8 bits follows.
//
// Parameters:
//   - table: the codes.
func (s *source) code(table *codeTable) int {
	limit := s.size + 8
	var v int
	if s.Position()+table.width <= limit {
		v = int(s.LittleReader.VLC(table.VLC))
		s.limit()
	} else {
		// FFmpeg uses the limit after the first level of the table. Thus the second level gets the bits after the limit.
		first := uint64(s.Peek(table.width))
		start := s.Position()
		s.SetPosition(limit)
		var data [8]byte
		binary.LittleEndian.PutUint64(data[:], first|uint64(s.Peek(16))<<table.width)
		r := bitio.NewLittleReader(data[:])
		v = int(r.VLC(table.VLC))
		s.SetPosition(min(start+r.Position(), limit))
	}
	if v < 0 {
		v = s.bits(s.bits(3) + 1)
	}
	return v
}

// signedCode reads a code for a signed number.
//
// Parameters: refer to [source.code].
func (s *source) signedCode(table *codeTable) int {
	v := s.code(table)
	if v&1 != 0 {
		return (v + 1) >> 1
	}
	return -(v >> 1)
}

// long reads the low bits of a number. The code contains the number of bits and the two bits before them.
//
// Parameters:
//   - code: the code. If it is less than 4, it is the number.
func (s *source) long(code int) int {
	n := code >> 2
	return 4<<n - 4 + (code&3)<<n + s.bits(n)
}

// codeTable contains variable-length codes.
type codeTable struct {
	*bitio.VLC
	width int // The number of bits in the first level.
}

// newCodes makes a table from pairs of a symbol and a length. The codes are in ascending order.
//
// Parameters:
//   - pairs: the pairs. The symbol is one more than its value, and zero is the special code of [source.code].
//   - width: the number of bits in the first level.
func newCodes(pairs [][2]uint8, width int) *codeTable {
	symbols, lengths := make([]uint8, len(pairs)), make([]int8, len(pairs))
	for i, p := range pairs {
		symbols[i], lengths[i] = p[0], int8(p[1])
	}
	codes := bitio.CodesFromLengths(lengths, symbols)
	for i := range codes {
		c := &codes[i]
		c.Symbol--
		c.Bits = bits.Reverse32(c.Bits) >> (32 - c.Length) // The first bit is the lowest one.
	}
	v, err := bitio.NewLittleVLC(width, codes)
	if err != nil {
		panic(err)
	}
	return &codeTable{v, width}
}

// sines contains the sine for each phase.
var sines = func() (t [circle]float32) {
	for i := range t {
		t[i] = float32(libm.Sin(2 * float64(i) * math.Pi / circle))
	}
	return t
}()

// addTone adds the largest two frequencies of a tone to a spectrum.
//
// Parameters:
//   - spectrum: the spectrum, which starts at the frequency of the tone.
//   - v: the amplitude and the phase of the tone.
func addTone(spectrum []tx.Complex[float32], v tx.Complex[float32]) {
	s, re, im := spectrum[:2], float32(v.Re), float32(v.Im)
	s[0].Re += re
	s[0].Im += im
	s[1].Re -= re
	s[1].Im -= im
}
