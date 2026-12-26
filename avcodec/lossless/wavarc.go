// WavArc audio decoder
// Copyright (c) 2023 Paul B Mahol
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

// Ported to Go from libavcodec/wavarc.c in FFmpeg 9.1.

package lossless

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	wavarcHeader  = 52 // The size of the header.
	wavarcCopy    = 640
	wavarcHistory = 70 // The largest number of coefficients.
	wavarcBlock   = 570
)

// wavarcCommand is what the decoder does for a block type.
type wavarcCommand uint8

const (
	wavarcSamples wavarcCommand = iota
	wavarcFill                  // All samples have the same value.
	wavarcSetShift
	wavarcSetSize
	wavarcSetShortSize // The size has 8 bits.
	wavarcEnd
)

// wavarcType describes a block type.
type wavarcType struct {
	command wavarcCommand
	isRice  bool // The block has a residual with Rice codes.
	isCoded bool // The block has a residual with arithmetic codes.
	hasTaps bool // The block has the coefficients of a linear predictor.
	order   int  // The order of the fixed predictor.
}

// wavarcMethod describes a compression method.
type wavarcMethod struct {
	history int // The number of samples that the predictors can use.
	block   int // The initial number of samples in a block.
	types   []wavarcType
}

// wavarcMethods contains the methods. The tag of the stream selects the method.
var wavarcMethods = map[string]*wavarcMethod{
	"0CPY": {0, wavarcCopy, nil},
	"1DIF": {4, 256, []wavarcType{
		{isRice: true}, {isRice: true, order: 1}, {isRice: true, order: 2}, {isRice: true, order: 3}, {}, {command: wavarcFill},
		{command: wavarcSetShift}, {command: wavarcSetShortSize}, {command: wavarcEnd},
	}},
	"2SLP": &wavarcLinear, "3NLP": &wavarcLinear, "4ALP": &wavarcLinear,
	"5ELP": {wavarcHistory, wavarcBlock, []wavarcType{
		{isRice: true, hasTaps: true}, {isRice: true, hasTaps: true, order: 1}, {isRice: true, hasTaps: true, order: 2},
		{isRice: true, order: 1}, {isRice: true}, {isRice: true, order: 2}, {isRice: true, hasTaps: true, order: 3},
		{isRice: true, order: 3}, {}, {command: wavarcFill}, {command: wavarcSetShift}, {command: wavarcSetSize},
		{command: wavarcEnd}, {isCoded: true, hasTaps: true}, {isCoded: true, hasTaps: true, order: 1},
		{isCoded: true, hasTaps: true, order: 2}, {isCoded: true, order: 1}, {isCoded: true}, {isCoded: true, order: 2},
		{isCoded: true, hasTaps: true, order: 3}, {isCoded: true, order: 3},
	}},
}

// wavarcLinear is the method with a linear predictor and Rice codes.
var wavarcLinear = wavarcMethod{wavarcHistory, wavarcBlock, []wavarcType{
	{isRice: true, hasTaps: true}, {isRice: true, order: 1}, {isRice: true}, {isRice: true, order: 2}, {isRice: true, order: 3}, {},
	{command: wavarcFill}, {command: wavarcSetShift}, {command: wavarcSetSize}, {command: wavarcEnd},
}}

func init() {
	audiodec.Register(audiodec.Codec{Name: "wavarc", LongName: "Waveform Archiver", New: newWavArc})
}

// wavarc is the decoder for WavArc.
type wavarc struct {
	audiodec.Base
	reservoir  audiodec.Reservoir
	method     *wavarcMethod
	isFinished bool // The stream had the command for the end, or a block without samples.
	depth      int  // The number of bits in a sample.
	block      int  // The number of samples in a block.
	shift      int  // The number of low bits that are zero in all samples.
	taps       [wavarcHistory]int32
	coder      wavarcCoder
	coded      [wavarcBlock]int32
	// The history and the block of each channel. If there are two channels, the history of the second channel can be its samples
	// or their difference to the first channel, thus the decoder keeps both.
	samples           [2][wavarcCopy]int32
	second, different [wavarcHistory]int32
}

// newWavArc creates a decoder for WavArc.
//
// Parameters:
//   - stream: the format of the stream.
func newWavArc(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	header := stream.Extradata
	if len(header) < wavarcHeader || string(header[16:20]) != "RIFF" || string(header[24:32]) != "WAVEfmt " {
		return nil, audiodec.ErrHeader
	}
	channels := int(binary.LittleEndian.Uint16(header[38:]))
	if channels != 1 && channels != 2 {
		return nil, audiodec.ErrChannels
	}
	d := &wavarc{
		Base:   audiodec.NewBase(stream, avutil.SampleNone),
		method: wavarcMethods[string(binary.LittleEndian.AppendUint32(nil, uint32(stream.Tag)))],
		depth:  int(binary.LittleEndian.Uint16(header[50:])),
	}
	d.Stream.Layout = avutil.DefaultLayout(channels)
	d.Stream.SampleRate = int(int32(binary.LittleEndian.Uint32(header[40:])))
	switch d.depth {
	case 8:
		d.Stream.SampleFormat = avutil.SampleU8Planar
	case 16:
		d.Stream.SampleFormat = avutil.SampleS16Planar
	default:
		return nil, audiodec.ErrHeader
	}
	if d.method == nil {
		return nil, audiodec.ErrHeader
	}
	d.block = d.method.block
	d.reservoir.Size = d.block * 16
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *wavarc) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.reservoir.Decode(&d.Base, packet, emit, func(data []byte, start int) (int, error) {
		if d.isFinished {
			return 8 * len(data), nil
		}
		r := bitio.NewReader(data)
		r.Skip(start)
		if d.method.types == nil {
			d.copySamples(&r)
		} else if err := d.frame(&r); err != nil || d.isFinished {
			return 8 * len(data), err
		}
		if r.Position()/8 > len(data) {
			return r.Position(), nil
		}
		if d.block == 0 {
			d.isFinished = true
			return 0, audiodec.ErrPacket
		}
		d.output()
		return r.Position(), nil
	})
}

// output makes a frame from the samples.
func (d *wavarc) output() {
	f := d.NewFrame(d.block)
	for i, dst := range f.Data {
		src := d.samples[i][d.method.history:][:d.block]
		if d.depth == 8 {
			for j, v := range src {
				dst[j] = byte(v<<d.shift) + 0x80
			}
			continue
		}
		dst := avutil.View[int16](dst)
		for j, v := range src {
			dst[j] = int16(v << d.shift)
		}
	}
}

// copySamples reads samples that are not compressed.
//
// Parameters:
//   - r: the data.
func (d *wavarc) copySamples(r *bitio.Reader) {
	channels := d.Channels()
	d.block = min(wavarcCopy, r.Left()/(channels*d.depth))
	for i := range d.block {
		for j := range channels {
			if d.depth == 8 {
				d.samples[j][i] = int32(r.Bits(8)) - 0x80
			} else {
				v := r.Bits(16)
				d.samples[j][i] = int32(int16(v>>8 | v<<8))
			}
		}
	}
}

// wavarcUnsigned reads an unsigned Rice code.
//
// Parameters:
//   - r: the data.
//   - k: the parameter of the code.
func wavarcUnsigned(r *bitio.Reader, k int) uint32 {
	high := uint32(r.Unary(r.Left()))
	return high<<k | r.Bits(k)
}

// wavarcSigned reads a signed Rice code.
//
// Parameters:
//   - r: the data.
//   - k: the parameter of the code.
func wavarcSigned(r *bitio.Reader, k int) int32 { return bitio.Unzigzag(wavarcUnsigned(r, k)) }

// frame decodes the blocks of a frame. There is one block with samples for each channel.
//
// Parameters:
//   - r: the data.
func (d *wavarc) frame(r *bitio.Reader) error {
	history := d.method.history
	hasDifference := false
	for channel := 0; channel < d.Channels(); {
		if r.Left() <= 0 {
			return audiodec.ErrPacket
		}
		number := wavarcUnsigned(r, 1)
		if number >= uint32(len(d.method.types)) {
			return audiodec.ErrPacket
		}
		kind := &d.method.types[number]
		switch kind.command {
		case wavarcEnd:
			d.isFinished = true
			return nil
		case wavarcSetShortSize:
			d.block = int(r.Bits(8))
			continue
		case wavarcSetSize:
			if d.block = int(wavarcUnsigned(r, 8)); d.block > wavarcBlock {
				d.block = wavarcBlock
				return audiodec.ErrPacket
			}
			continue
		case wavarcSetShift:
			if d.shift = int(wavarcUnsigned(r, 2)); d.shift > 31 {
				d.shift = 0
				return audiodec.ErrPacket
			}
			continue
		case wavarcFill:
			value := r.Signed(d.depth) - 1<<(d.depth-1)
			block := d.samples[channel][history:][:d.block]
			for i := range block {
				block[i] = value
			}
		case wavarcSamples:
			if err := d.readSamples(r, kind, channel); err != nil {
				return err
			}
		}
		if d.Channels() == 1 {
			copy(d.samples[0][:history], d.samples[0][d.block:])
			break
		}
		if channel == 0 {
			hasDifference = r.Flag()
			d.finishFirst(hasDifference)
		} else {
			d.finishSecond(hasDifference)
		}
		channel++
	}
	return nil
}

// finishFirst prepares the history for the next frame of the first channel and for the present frame of the second channel.
//
// Parameters:
//   - hasDifference: true if the second channel has the difference to the first channel.
func (d *wavarc) finishFirst(hasDifference bool) {
	last := &d.second
	if hasDifference {
		last = &d.different
	}
	for i := range d.method.history {
		d.samples[0][i] = d.samples[0][d.block+i] >> d.shift
		d.samples[1][i] = last[i] >> d.shift
	}
}

// finishSecond calculates the samples of the second channel and keeps its history.
//
// Parameters:
//   - hasDifference: refer to [wavarc.finishFirst].
func (d *wavarc) finishSecond(hasDifference bool) {
	history := d.method.history
	first, second := &d.samples[0], &d.samples[1]
	if hasDifference {
		for i := range d.block {
			second[history+i] += first[history+i]
		}
	}
	for i := range history {
		d.second[i] = second[d.block+i]
		d.different[i] = d.second[i] - first[d.block+i]
	}
}

// readSamples reads the residual of a block and adds the prediction.
//
// Parameters:
//   - r: the data.
//   - kind: the type of the block.
//   - channel: the number of the channel.
func (d *wavarc) readSamples(r *bitio.Reader, kind *wavarcType, channel int) error {
	history := d.method.history
	samples := d.samples[channel][:history+d.block]
	block, k := samples[history:], 0
	if kind.isRice {
		k = int(wavarcUnsigned(r, d.depth/8)) + 1
		if k <= 0 || k >= 32 {
			return audiodec.ErrPacket
		}
	}
	taps := d.taps[:0]
	if kind.hasTaps {
		order := wavarcUnsigned(r, 2)
		if order > wavarcHistory {
			return audiodec.ErrPacket
		}
		taps = d.taps[:order]
		for i := range taps {
			taps[len(taps)-1-i] = wavarcSigned(r, 2)
		}
	}
	if clear(block); kind.isRice {
		for i := range block {
			block[i] = wavarcSigned(r, k)
		}
	}
	if kind.isCoded {
		if err := d.readCoded(r, d.coded[:d.block]); err != nil {
			return err
		}
		for i, v := range d.coded[:d.block] {
			block[i] += v
		}
	}
	if !kind.hasTaps {
		addFixed(samples, history, kind.order)
		return nil
	}
	if kind.order == 0 {
		addLinear(samples, history, taps)
		return nil
	}
	// The input of the fixed predictor is the output of the linear predictor, which starts without a history.
	var saved [wavarcHistory]int32
	copy(saved[:], samples)
	clear(samples[:history])
	addLinear(samples, history, taps)
	copy(samples[:history], saved[:])
	if kind.order == 3 && kind.isCoded {
		for i, v := range d.coded[:d.block] {
			block[i] += v // The format adds these values two times.
		}
	}
	addFixed(samples, history, kind.order)
	return nil
}

// addLinear adds the prediction of a linear predictor to the residual.
//
// Parameters:
//   - samples: the history and the residual.
//   - start: the position of the residual.
//   - taps: the coefficients. The last one is for the previous sample.
func addLinear(samples []int32, start int, taps []int32) {
	for i := start; i < len(samples); i++ {
		sum := int32(15)
		window := samples[i-len(taps):][:len(taps)]
		for j, tap := range taps {
			sum += tap * window[j]
		}
		samples[i] += sum >> 4
	}
}

// addFixed adds the prediction of a fixed predictor to the residual.
//
// Parameters:
//   - samples: the history and the residual.
//   - start: the position of the residual.
//   - order: the order of the predictor, from 0 to 3.
func addFixed(samples []int32, start, order int) {
	if order > 0 {
		predictFixed(samples[start-shortenFixed3:], order, 0)
	}
}

// wavarcCoder is an arithmetic decoder with 16 bits. The frequencies of the 256 symbols do not change in a block.
type wavarcCoder struct {
	low, high, value uint16
	limits           [257]uint16 // The sum of the frequencies of all lower symbols.
}

// readCoded reads a residual with arithmetic codes.
//
// Parameters:
//   - r: the data.
//   - block: the function fills it.
func (d *wavarc) readCoded(r *bitio.Reader, block []int32) error {
	size := int(r.Bits(12))
	data := *r
	r.Skip(size)
	c := &d.coder
	if !c.readModel(&data) {
		return audiodec.ErrPacket
	}
	c.low, c.high, c.value = 0, 0xFFFF, uint16(data.Bits(16))
	if c.limits[256] == 0 {
		return audiodec.ErrPacket
	}
	for i := range block {
		symbol := c.symbol()
		if !c.normalize(&data, symbol) {
			return audiodec.ErrPacket
		}
		block[i] = int32(symbol) - 0x80
	}
	return nil
}

// readModel reads the frequencies of the symbols. The result is false if the data ends before.
//
// Parameters:
//   - r: the data.
func (c *wavarcCoder) readModel(r *bitio.Reader) bool {
	var frequencies [256]byte
	for first, last := int(r.Bits(8)), int(r.Bits(8)); ; last = int(r.Bits(8)) {
		for ; first <= last; first++ {
			if r.Left() < 8 {
				return false
			}
			frequencies[first] = byte(r.Bits(8))
		}
		if r.Left() < 8 {
			return false
		}
		if first = int(r.Bits(8)); first == 0 {
			break
		}
	}
	for i, frequency := range frequencies {
		c.limits[i+1] = c.limits[i] + uint16(frequency)
	}
	return true
}

// symbol returns the next symbol.
func (c *wavarcCoder) symbol() int {
	total := uint32(c.limits[256])
	position := uint16((total - 1 + uint32(int32(c.value)-int32(c.low))*total) / (uint32(c.high-c.low) + 1))
	i := 255
	for position < c.limits[i] {
		i--
	}
	return i
}

// normalize changes the interval to the interval of a symbol and reads more bits. The result is false if the data is incorrect.
//
// Parameters:
//   - r: the data.
//   - symbol: the symbol.
func (c *wavarcCoder) normalize(r *bitio.Reader, symbol int) bool {
	total := uint32(c.limits[256])
	size := uint32(c.high-c.low) + 1
	c.high = uint16(size*uint32(c.limits[symbol+1])/total + uint32(c.low) - 1)
	c.low += uint16(size * uint32(c.limits[symbol]) / total)
	for c.high >= c.low {
		if (c.high^c.low)&0x8000 != 0 {
			if c.low&0x4000 == 0 || c.high&0x4000 != 0 {
				return true
			}
			c.value ^= 0x4000
			c.low &= 0x3FFF
			c.high |= 0x4000
		}
		c.low <<= 1
		c.high = c.high<<1 | 1
		if c.high < c.low || r.Left() <= 0 {
			break
		}
		c.value = c.value<<1 | uint16(r.Bit())
		if c.low > c.value || c.high < c.value {
			break
		}
	}
	return false
}
