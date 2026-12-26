// RealAudio Lossless decoder
// Copyright (c) 2012 Konstantin Shishkov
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

// Ported to Go from libavcodec/ralf.c in FFmpeg 9.1.

// Package ralf contains the decoder for RealAudio Lossless.
package ralf

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	headerSize = 24
	version    = 0x103
	fullPacket = 8192 // A packet of this size continues in the next packet.
	mostBlocks = 4096 // The maximum number of blocks in a packet.
	mostLength = 4096 // The maximum number of samples in a block.
	mostTaps   = 64
	raw        = 642 // The predictor for a block that is not compressed.

	// invalidExtension is the result of FFmpeg for an Exp-Golomb code that is too long.
	invalidExtension = -0x41444E49
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "ralf", LongName: "RealAudio Lossless", ChannelsFromData: true, New: newDecoder})
}

// decoder is the decoder for RealAudio Lossless. A packet has a table with the sizes of the blocks, and then the blocks. Each
// block has a linear predictor and the residual of each channel.
type decoder struct {
	audiodec.Base
	largest   int // The maximum number of samples in a frame.
	hasPacket bool
	data      [2 * fullPacket]byte // A packet that is in two parts.
	sizes     []int                // The sizes of the blocks of a packet.
	channels  [2]channel
}

// channel is a block of a channel.
type channel struct {
	bias      int32 // The mean value of the samples.
	precision int   // The number of fraction bits in the coefficients.
	order     int   // The number of coefficients.
	taps      [mostTaps]int32
	samples   [mostLength]int32
}

// newDecoder creates a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	header := stream.Extradata
	if len(header) < headerSize || string(header[:4]) != "LSD:" {
		return nil, audiodec.ErrHeader
	}
	if v := binary.BigEndian.Uint16(header[4:]); v != version {
		return nil, fmt.Errorf("%w: RealAudio Lossless version %X", avutil.ErrUnsupported, v)
	}
	channels := int(binary.BigEndian.Uint16(header[8:]))
	if channels < 1 || channels > 2 {
		return nil, audiodec.ErrChannels
	}
	rate, largest := binary.BigEndian.Uint32(header[12:]), int32(binary.BigEndian.Uint32(header[16:]))
	if rate < 8000 || rate > 96000 || largest == 0 || largest > 1<<20 {
		return nil, audiodec.ErrHeader
	}
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleS16Planar), largest: max(int(largest), int(rate))}
	d.Stream.SampleRate, d.Stream.Layout = int(rate), avutil.DefaultLayout(channels)
	return d, nil
}

// Flush implements [avcodec.Flusher].
func (d *decoder) Flush() { d.hasPacket = false }

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.packet))
}

// packet decodes a packet. If the packet is in two parts, the function keeps the first part.
//
// Parameters:
//   - data: the packet.
func (d *decoder) packet(data []byte) error {
	switch {
	case d.hasPacket:
		// The second part also starts with the table.
		d.hasPacket = false
		if len(data) < 2 || len(data) > fullPacket {
			return audiodec.ErrPacket
		}
		table := 2 + (int(binary.BigEndian.Uint16(data))+7)/8
		if table+1 > len(data) || !bytes.Equal(data[:table], d.data[:table]) {
			return audiodec.ErrPacket
		}
		copy(d.data[fullPacket:], data[table:])
		data = d.data[:fullPacket+len(data)]
	case len(data) == fullPacket:
		copy(d.data[:], data)
		d.hasPacket = true
		return nil
	}
	return d.frame(data)
}

// frame decodes a complete packet. An incorrect block ends the frame.
//
// Parameters:
//   - data: the packet.
func (d *decoder) frame(data []byte) error {
	if len(data) < 5 {
		return audiodec.ErrPacket
	}
	size := int(binary.BigEndian.Uint16(data)) // The number of bits in the table.
	start := 2 + (size+7)/8
	if len(data) < start+1 {
		return audiodec.ErrPacket
	}
	table := bitio.NewReader(data[2:])
	d.sizes = d.sizes[:0]
	for table.Position() < size {
		if len(d.sizes) == mostBlocks {
			return audiodec.ErrPacket
		}
		d.sizes = append(d.sizes, int(table.Bits(13+d.Channels())))
		if table.Flag() {
			table.Skip(9) // The time of the block.
		}
	}
	f := d.NewFrame(d.largest)
	planes := audiodec.Planes[int16](f)
	data, f.Samples = data[start:], 0
	for _, size := range d.sizes {
		if size > len(data) {
			break
		}
		r := bitio.NewReader(data[:size])
		length := blockLength(&r)
		if f.Samples+length > d.largest || !d.readBlock(&r, planes, f.Samples, length) {
			break
		}
		f.Samples += length
		data = data[size:]
	}
	if f.Samples == 0 {
		d.Discard()
	}
	return nil
}

// blockLength reads the number of samples in a block.
//
// Parameters:
//   - r: the block.
func blockLength(r *bitio.Reader) int {
	ones := 0
	for ones < 6 && r.Flag() {
		ones++
	}
	switch ones {
	case 5:
		return 64
	case 6:
		return 128
	}
	return mostLength >> ones
}

// readBlock decodes a block. The result is false if the block is incorrect.
//
// Parameters:
//   - r: the block.
//   - planes: the samples of the frame.
//   - start, length: the position of the block in the frame.
func (d *decoder) readBlock(r *bitio.Reader, planes [][]int16, start, length int) bool {
	mode, sets, depths := 0, [2]int{}, [2]int{16, 16}
	if len(planes) == 2 {
		if mode = int(r.Bits(2)) + 1; mode >= 2 {
			sets[1], depths[1] = 2, 17 // The second channel is a difference.
		}
		if mode == 4 {
			sets[0] = 1
		}
	}
	for i := range planes {
		c := &d.channels[i]
		c.read(r, &tables()[sets[i]], length, depths[i])
		if c.order > 0 {
			c.predict(length, depths[i])
		}
		if r.Left() < 0 {
			return false
		}
	}
	first, second := &d.channels[0], &d.channels[1]
	for i, v := range first.samples[:length] {
		a := v + first.bias
		if mode == 0 {
			planes[0][start+i] = int16(a)
			continue
		}
		b := second.samples[i] + second.bias
		switch mode {
		case 2:
			b = a - b
		case 3:
			a, b = a+b, a
		case 4:
			// The first channel is the mean value. Its lowest bit is the same as the lowest bit of the difference.
			sum := a*2 | b&1
			a, b = (sum+b)/2, (sum-b)/2
		}
		planes[0][start+i], planes[1][start+i] = int16(a), int16(b)
	}
	return true
}

// extend completes a value whose code has only a small range. The lowest and the highest symbol mean that more bits follow.
//
// Parameters:
//   - r: the block.
//   - symbol: the symbol from the table.
//   - limit: the largest value of the table.
//   - lowBits: the number of low bits that follow the value.
func extend(r *bitio.Reader, symbol, limit int32, lowBits int) int32 {
	v := symbol - limit
	switch symbol {
	case 0:
		v = -limit - extension(r)
	case 2 * limit:
		v = limit + extension(r)
	}
	return v<<lowBits | int32(r.Bits(lowBits))
}

// extension reads an Exp-Golomb code. The code has 25 bits or less.
//
// Parameters:
//   - r: the block.
func extension(r *bitio.Reader) int32 {
	zeros := min(bits.LeadingZeros32(r.Peek(32)), 31)
	if zeros > 12 {
		r.Skip(2*zeros + 1)
		return invalidExtension
	}
	r.Skip(zeros)
	return int32(r.Bits(zeros+1)) - 1
}

// read reads the predictor and the residual of a block. The order of the predictor is zero if the samples do not need one.
//
// Parameters:
//   - r: the block.
//   - t: the tables for the type of the channel.
//   - length: the number of samples.
//   - depth: the number of bits in a sample that is not compressed.
func (c *channel) read(r *bitio.Reader, t *tableSet, length, depth int) {
	samples := c.samples[:length]
	predictor := int(r.VLC(t.predictor()))
	c.order = 0
	if predictor == raw {
		for i := range samples {
			samples[i] = int32(r.Bits(depth))
		}
		c.bias = 0
		return
	}
	c.bias = extend(r, r.VLC(t.bias()), 127, 4)
	switch {
	case predictor == 0:
		clear(samples)
		return
	case predictor > 1:
		scale := (predictor - 2) >> 6
		c.precision, c.order = scale+3, predictor-scale<<6-1
		c.readTaps(r, &t.taps[scale], scale)
	}

	mode := int(r.VLC(t.mode()))
	limit, lowBits := int32(6), 0
	var table *bitio.VLC
	if mode < len(t.short) {
		table = t.short[mode]()
	} else {
		limit, lowBits = 10, min((mode/5-3)/2, 10)
		if lowBits > 9 && mode%5 != 2 {
			lowBits--
		}
		table = t.long[mode-len(t.short)]()
	}
	for i := 0; i < length; i += 2 {
		pair := r.VLC(table)
		a := extend(r, pair/(2*limit+1), limit, 0)
		b := extend(r, pair%(2*limit+1), limit, 0)
		samples[i] = a<<lowBits | int32(r.Bits(lowBits))
		samples[i+1] = b<<lowBits | int32(r.Bits(lowBits))
	}
}

// readTaps reads the coefficients of the predictor. The size of a coefficient selects the table for the next one.
//
// Parameters:
//   - r: the block.
//   - tables: the tables for the precision of the coefficients. The table in the middle is for a small coefficient.
//   - lowBits: the number of low bits that are not in the tables.
func (c *channel) readTaps(r *bitio.Reader, tables *[tapTables]table, lowBits int) {
	size, tap := 0, int32(0)
	for i := range c.order {
		t := extend(r, r.VLC(tables[tapTables/2+size]()), 21, lowBits)
		if size == 0 {
			tap -= 12 << lowBits
		}
		tap = t - tap
		c.taps[c.order-1-i] = tap
		high := tap >> lowBits
		if size = min(bits.Len32(uint32(max(high, -high))), tapTables/2); high < 0 {
			size = -size
		}
	}
}

// predict adds the prediction to the residual.
//
// Parameters:
//   - length: the number of samples.
//   - depth: the maximum number of bits in the prediction.
func (c *channel) predict(length, depth int) {
	samples := c.samples[:length]
	taps := c.taps[:c.order]
	half, limit := int32(1)<<(c.precision-1), int32(1)<<depth
	for i := 1; i < length; i++ {
		order := min(len(taps), i)
		sum := audiodsp.Product.Best(taps[len(taps)-order:], samples[i-order:])
		if sum < 0 {
			sum = max((sum+half-1)>>c.precision, -limit)
		} else {
			sum = min(int32(uint32(sum+half)>>c.precision), limit-1)
		}
		samples[i] += sum
	}
}
