// Windows Media Audio Lossless decoder
// Copyright (c) 2007 Baptiste Coudurier, Benjamin Larsson, Ulion
// Copyright (c) 2008 - 2011 Sascha Sommer, Benjamin Larsson
// Copyright (c) 2011 Andreas Öman
// Copyright (c) 2011 - 2012 Mashiat Sarker Shakkhar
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

// Ported to Go from libavcodec/wmalosslessdec.c in FFmpeg 9.1.

package wma

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// flagNewFilters is a bit in the flags of WMA Lossless. The adaptive filters then change all steps in use, and a tile can have a
// filter with linear prediction.
const flagNewFilters = 0x100

const (
	largestLosslessTile = 1 << 14
	maxShortOrder       = 16  // The largest number of weights in the short filter.
	maxMixOrder         = 32  // The largest number of samples from each channel for the mix filter.
	maxAdaptiveOrder    = 256 // The largest number of weights in an adaptive filter.
	maxAdaptiveFilters  = 8

	manyOnes = 32  // A number with this number of ones at the start has more bits.
	safeBits = 128 // The largest number of bits of a correct number, or more.

	slowSpeed = 8 // The size of the steps of the adaptive filters.
	fastSpeed = 16
)

// losslessChannel has the state of a channel.
type losslessChannel struct {
	isCoded bool   // The present tile has data for this channel.
	average uint32 // The average of the last numbers, multiplied.
	filters adaptiveFilters

	// The numbers from the stream, and then the samples. The samples before them are for the short filter.
	block   [maxShortOrder + largestLosslessTile]int32
	weights []int16 // The weights of the mix filter.
	current [maxProChannels]int16
}

// samples returns the samples of the present tile.
//
// Parameters:
//   - size: the number of samples.
func (c *losslessChannel) samples(size int) []int32 { return c.block[maxShortOrder:][:size] }

// losslessDecoder converts packets to frames.
type losslessDecoder struct {
	audiodec.Base
	packets
	tiling
	flags      uint32
	sampleBits int
	channel    []losslessChannel
	planes16   [][]int16 // The samples of the present frame.
	planes32   [][]int32

	// These are the parameters from the last tile at which a decoder can start.
	isReady      bool // There was such a tile.
	isMixed      bool // The two channels are a sum and a difference.
	averageShift int
	step         int32 // The factor for the samples.

	hasShort     bool
	shortShift   int
	shortWeights []int16

	hasMix   bool
	mixShift int
	history  adaptiveHistory[int32] // The last samples of all channels.

	channelList [maxProChannels]int
}

// newLosslessDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newLosslessDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	const largestPacket = 1 << 21
	header, err := parseHeader(stream)
	if err != nil || stream.BlockAlign > largestPacket || stream.SampleRate <= 0 {
		return nil, audiodec.ErrHeader
	}
	d := &losslessDecoder{
		Base: audiodec.NewBase(stream, avutil.SampleS16Planar), flags: header.flags, sampleBits: header.sampleBits,
	}
	switch d.sampleBits {
	case 16:
	case 24:
		d.Stream.SampleFormat, d.Stream.BitsPerRawSample = avutil.SampleS32Planar, 24
	default:
		return nil, audiodec.ErrHeader
	}
	d.Stream.Layout = header.layout(stream.Layout)
	channels := d.Channels()
	if channels < 1 || channels > maxProChannels {
		return nil, audiodec.ErrChannels
	}
	if d.tiling, err = newTiling(frameBits(stream.SampleRate, 3, d.flags), d.flags, channels); err != nil {
		return nil, err
	}
	d.packets = newPackets(kindLossless, stream.BlockAlign, d.flags, largestProBuf*channels)
	d.decode = d.decodeFrame
	d.channel = make([]losslessChannel, channels)
	for i := range d.channel {
		c := &d.channel[i]
		if d.sampleBits == 16 {
			c.filters = &adaptiveList[int16]{adapt: audiodsp.Adapt.Best}
		} else {
			c.filters = &adaptiveList[int32]{adapt: audiodsp.Adapt32.Best}
		}
	}
	return d, nil
}

// Flush removes the effect of the packets before the next one.
func (d *losslessDecoder) Flush() {
	d.isLost, d.isDone, d.isReady = true, false, false
	d.savedBits, d.start = 0, 0
}

// Decode makes frames from each packet, and from the data that remains after the last packet.
func (d *losslessDecoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet != nil {
		return d.Run(packet, emit, func(data []byte) (int, error) { return d.Until(data, d.next) })
	}
	for d.savedBits > d.frame.Position() {
		d.isDone = false
		if !d.decodeFrame(&d.frame) {
			d.savedBits = 0
		}
		if d.isLost {
			d.savedBits = 0
			d.Discard()
			return audiodec.ErrPacket
		}
		if d.Frame() != nil {
			if err := d.Send(emit, avutil.NoTimestamp, 0); err != nil {
				return err
			}
		}
	}
	return nil
}

// decodeFrame decodes a frame.
//
// Parameters:
//   - r: the data.
func (d *losslessDecoder) decodeFrame(r *bitio.Reader) (more bool) {
	size := 0
	if d.hasSizes {
		size = int(r.Bits(d.sizeBits))
	}
	isFixed := r.Flag() || d.most == 1
	if d.readTiles(r, isFixed, true, d.readTileSize) != nil {
		d.isLost = true
		return false
	}
	if d.flags&flagRange != 0 {
		r.Skip(8)
	}
	count := d.frameSize
	if r.Flag() {
		n := bits.Len(uint(d.frameSize))
		if r.Flag() {
			r.Skip(n) // The number of samples to remove at the start. FFmpeg does not use it.
		}
		if r.Flag() {
			if count -= int(r.Bits(n)); count <= 0 {
				return true
			}
		}
	}

	f := d.NewFrame(d.frameSize)
	if d.sampleBits == 16 {
		d.planes16 = audiodec.Planes[int16](f)
	} else {
		d.planes32 = audiodec.Planes[int32](f)
	}
	for isLast := false; !isLast; {
		var block tile
		var channels []int
		block, channels, isLast = d.nextTile(d.channelList[:0])
		if d.decodeTile(r, block, channels) != nil {
			d.isLost = true
			return false
		}
	}
	f.Trim(0, count, avutil.Rational{})
	return d.endFrame(r, size)
}

// readTileSize reads the number of samples in a tile.
//
// Parameters:
//   - r: the data.
func (d *losslessDecoder) readTileSize(r *bitio.Reader) int {
	return d.smallest * (int(r.Bits(max(bits.Len(uint(d.most-1)), 1))) + 1)
}

// decodeTile decodes one tile. The data always has all channels, but only some channels can use it.
//
// Parameters:
//   - r: the data.
//   - block: the tile.
//   - channels: the channels that use the tile.
func (d *losslessDecoder) decodeTile(r *bitio.Reader, block tile, channels []int) error {
	isStart := r.Flag()
	if isStart {
		if err := d.readParameters(r); err != nil {
			return err
		}
	}
	isRaw := r.Flag()
	if !isRaw {
		if !d.isReady {
			return errBlock
		}
		for i := range d.channel {
			d.channel[i].isCoded = r.Flag()
		}
		if d.flags&flagNewFilters != 0 && r.Flag() {
			// The decoder does not have this filter. The samples are not correct.
			order := int(r.Bits(5)) + 1
			size := int(r.Bits(4))
			size += int(r.Bits(3)) + 1
			r.Skip(order * size * len(d.channel))
		}
	}
	if r.Left() < 1 {
		return errBlock
	}
	shift := 0 // The number of zeros at the end of each sample.
	if r.Flag() {
		shift = int(r.Bits(5))
	}
	if isRaw {
		size := d.sampleBits - shift
		if size <= 0 {
			return errBlock
		}
		for i := range d.channel {
			samples := d.channel[i].samples(block.size)
			for j := range samples {
				samples[j] = r.Signed(size)
			}
		}
	} else {
		if d.sampleBits < shift {
			return errBlock
		}
		d.decodeChannels(r, block.size, isStart)
	}

	for _, i := range channels {
		samples := d.channel[i].samples(block.size)
		if d.sampleBits == 16 {
			dst := d.planes16[i][block.start:][:block.size]
			for j, v := range samples {
				dst[j] = int16(v << shift)
			}
		} else {
			dst := d.planes32[i][block.start:][:block.size]
			for j, v := range samples {
				dst[j] = v << (8 + shift)
			}
		}
	}
	return nil
}

// readParameters reads the parameters of the filters, at a tile that does not use the samples before it.
//
// Parameters:
//   - r: the data.
func (d *losslessDecoder) readParameters(r *bitio.Reader) error {
	if r.Flag() {
		return errBlock // FFmpeg does not support arithmetic coding.
	}
	d.hasShort, d.isMixed, d.hasMix = r.Flag(), r.Flag(), r.Flag()
	for i := range d.channel {
		c := &d.channel[i]
		c.average = 0
		clear(c.block[:maxShortOrder])
	}
	if d.hasShort {
		order := int(r.Bits(4)) + 1
		d.shortShift = int(r.Bits(4))
		d.shortWeights = d.shortWeights[:0]
		for range order {
			d.shortWeights = append(d.shortWeights, int16(r.Bits(d.shortShift)+1))
		}
	}
	if d.hasMix {
		d.readMix(r)
	}

	hasWeights := r.Flag()
	d.isReady = false
	for i := range d.channel {
		if err := d.channel[i].filters.read(r, hasWeights); err != nil {
			return err
		}
	}
	d.isReady = true
	d.averageShift = int(r.Bits(3))
	d.step = int32(r.Bits(8)) + 1
	return nil
}

// readMix reads the parameters of the filter that uses the samples of all channels.
//
// Parameters:
//   - r: the data.
func (d *losslessDecoder) readMix(r *bitio.Reader) {
	order := (int(r.Bits(4)) + 1) * 2 * len(d.channel)
	d.mixShift = int(r.Bits(4))
	d.history = newAdaptiveHistory[int32](order)
	size := 0
	if r.Flag() {
		size = int(r.Bits(bits.Len(uint(d.mixShift)))) + 2
	}
	for i := range d.channel {
		c := &d.channel[i]
		c.weights, c.current = make([]int16, order), [maxProChannels]int16{}
		for j := range c.weights {
			c.weights[j] = int16(r.Bits(size))
		}
	}
	for i := range d.channel {
		for j := range i {
			d.channel[i].current[j] = int16(r.Bits(size))
		}
	}
}

// decodeChannels reads the numbers for all channels, and applies the filters.
//
// Parameters:
//   - r: the data.
//   - size: the number of samples in the tile.
//   - isStart: the tile does not use the samples before it.
func (d *losslessDecoder) decodeChannels(r *bitio.Reader, size int, isStart bool) {
	speed := int16(slowSpeed)
	if isStart {
		speed = fastSpeed
	}
	limit := int32(1) << (d.sampleBits - 1)
	for i := range d.channel {
		c := &d.channel[i]
		samples := c.samples(size)
		if !c.isCoded {
			clear(samples)
			continue
		}
		d.readNumbers(r, c, samples, isStart)
		c.filters.setSpeed(speed, d.flags&flagNewFilters != 0)
		c.filters.apply(samples, limit)
	}
	if d.hasMix {
		d.applyMix(size, limit)
	}
	if d.isMixed && len(d.channel) == 2 && (d.channel[0].isCoded || d.channel[1].isCoded) {
		first, second := d.channel[0].samples(size), d.channel[1].samples(size)
		for i, v := range second {
			first[i] -= v >> 1
			second[i] = v + first[i]
		}
	}
	for i := range d.channel {
		c := &d.channel[i]
		if d.hasShort {
			c.applyShort(d.shortWeights, d.shortShift, size)
		}
		if d.step != 1 {
			samples := c.samples(size)
			for j := range samples {
				samples[j] *= d.step
			}
		}
	}
}

// readNumbers reads the numbers of a channel, before the filters.
//
// Parameters:
//   - r: the data.
//   - c: the channel.
//   - samples: the function writes the numbers here.
//   - isStart: the tile does not use the samples before it.
func (d *losslessDecoder) readNumbers(r *bitio.Reader, c *losslessChannel, samples []int32, isStart bool) {
	t := d.tail(r.Position())
	if t.bits(1) != 0 { // The position of a sudden change. The decoder does not use it.
		t.bits(bits.Len(uint(len(samples))) - 1)
	}
	r.SetPosition(t.position)
	if isStart {
		c.average = r.Bits(d.sampleBits) << (d.averageShift + 1)
		n := d.sampleBits
		if d.isMixed {
			n++
		}
		samples[0] = r.Signed(n)
		samples = samples[1:]
	}
	for i := range samples {
		if r.Left() < safeBits {
			d.readLastNumbers(r, c, samples[i:])
			return
		}
		high := uint32(0)
		for n := manyOnes; n == manyOnes; {
			n = bits.LeadingZeros32(^r.Peek(manyOnes))
			high += uint32(n)
			r.Skip(n)
		}
		if high > 0 && r.Left() <= 0 {
			return
		}
		r.Skip(1)
		if high >= manyOnes {
			high += r.Bits(int(r.Bits(5)) + 1)
		}
		n := c.lowBits(d.averageShift)
		samples[i] = c.addNumber(high<<n+r.Bits(n), d.averageShift)
	}
}

// readLastNumbers is the part of readNumbers for the end of the data.
//
// Parameters: refer to readNumbers.
func (d *losslessDecoder) readLastNumbers(r *bitio.Reader, c *losslessChannel, samples []int32) {
	t := d.tail(r.Position())
	defer func() { r.SetPosition(t.position) }()
	for i := range samples {
		high := uint32(0)
		for ; t.bits(1) != 0; high++ {
			if t.position >= d.savedBits {
				return
			}
		}
		if high >= manyOnes {
			high += t.bits(int(t.bits(5)) + 1)
		}
		n := c.lowBits(d.averageShift)
		samples[i] = c.addNumber(high<<n+t.bits(n), d.averageShift)
	}
}

// lowBits returns the number of low bits of the next number. The high bits have a different code.
//
// Parameters:
//   - shift: the binary logarithm of the factor of the average, minus one.
func (c *losslessChannel) lowBits(shift int) int {
	average := (c.average + 1<<shift) >> (shift + 1)
	if average <= 1 {
		return 0
	}
	return bits.Len32((average-1)<<1|1) - 1
}

// addNumber adds a number to the average and returns it with its sign.
//
// Parameters:
//   - number: the number. The lowest bit has the sign.
//   - shift: refer to lowBits.
func (c *losslessChannel) addNumber(number uint32, shift int) int32 {
	c.average += number - c.average>>shift
	return bitio.Unzigzag(number)
}

// applyMix adds the prediction from the last samples of all channels.
//
// Parameters:
//   - size: the number of samples in the tile.
//   - limit: the largest sample, plus one.
func (d *losslessDecoder) applyMix(size int, limit int32) {
	h := &d.history
	var block [maxProChannels][]int32
	for i := range d.channel {
		block[i] = d.channel[i].samples(size)
	}
	round := int32(1) << d.mixShift >> 1
	for i := range size {
		values, steps := h.last()
		for ch := range d.channel {
			c := &d.channel[ch]
			if !c.isCoded {
				continue
			}
			sample := &block[ch][i]
			direction := sign(*sample)
			sum := round + audiodsp.Adapt32.Best(c.weights, values, steps, direction)
			for other := range ch {
				v := block[other][i]
				sum += v * int32(c.current[other])
				c.current[other] += direction * sign(v)
			}
			*sample += sum >> d.mixShift
		}
		for ch := len(d.channel) - 1; ch >= 0; ch-- {
			v := block[ch][i]
			h.add(min(max(v, -limit), limit-1), sign(v))
		}
	}
}

// applyShort applies the filter with weights that do not change, and keeps the last samples for the next tile.
//
// Parameters:
//   - weights, shift: the filter.
//   - size: the number of samples in the tile.
func (c *losslessChannel) applyShort(weights []int16, shift, size int) {
	order := len(weights)
	for i := maxShortOrder; i < maxShortOrder+size; i++ {
		last := c.block[i-order:][:order]
		var sum int32
		for j, w := range weights {
			sum += int32(w) * last[order-1-j]
		}
		c.block[i] += sum >> shift
	}
	// The next tile must not change these samples. Thus the decoder keeps them before the last operation.
	copy(c.block[:maxShortOrder], c.block[size:][:maxShortOrder])
}
