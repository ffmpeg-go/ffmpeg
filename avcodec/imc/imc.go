// IMC compatible decoder
//
// Copyright (c) 2002-2004 Maxim Poliakovski
// Copyright (c) 2006 Benjamin Larsson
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

// Ported to Go from libavcodec/imc.c in FFmpeg 9.1.

// Package imc contains the decoders for the Intel Music Coder (IMC) and the Indeo Audio Coder (IAC).
//
// A block has 256 coefficients in 32 bands. The decoder calculates from the levels of the bands which bands mask other bands.
// Thus it finds the number of bits for each coefficient.
package imc

import (
	"math"
	"sort"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	blockSize    = 64 // The number of bytes in a block. Each channel has one block.
	blockBits    = 8 * blockSize
	bands        = 32
	coefficients = 256
	mostRate     = 96000 // The highest sample rate of IAC.
	mostChannels = 2
	fixedBands   = 4  // The number of bands that have fixedBits in some frames.
	fixedBits    = 5  // The number of bits for each coefficient in these bands.
	mostBits     = 6  // The largest number of bits for a coefficient.
	silentLevel  = 16 // The code for a band that has no coefficients.
	longLevel    = 17 // The code for a level that has 4 more bits.
	smallest     = -1e20
	largest      = 1e20
	firstVolume  = 20000
	firstStep    = 0.18945      // The logarithm of 10^0.05703125.
	levelStep    = 0.83048      // The logarithm of 10^0.25.
	rawStep      = 0.4375       // The step of the levels in frames with formatRaw, as an exponent of 10.
	rawStepLog   = 1.4533435415 // The logarithm of 10^0.4375.
)

// These are the bits of the format of a block.
const (
	formatRaw   = 1 << iota // The levels do not have variable-length codes.
	formatFixed             // The first bands have a fixed number of bits.
	formatReset             // The levels do not depend on the last block.
)

func init() {
	audiodec.Register(
		audiodec.Codec{Name: "imc", LongName: "IMC (Intel Music Coder)", New: newDecoder, ChannelsFromData: true},
		audiodec.Codec{Name: "iac", LongName: "IAC (Indeo Audio Coder)", New: newDecoder},
	)
}

// books returns the codes for the levels. The first call makes them.
var books = sync.OnceValue(func() (t [4][4]*bitio.VLC) {
	const size = 9
	for i, n := range codeCounts {
		for j := range t[i] {
			t[i][j] = bitio.MustVLC(size, bitio.CodesFromLengths(codeLengths[i][j][:n], codeSymbols[i][j][:n]))
		}
	}
	return t
})

// masking contains the tables that tell how much a band masks the other bands.
type masking struct {
	ends, starts               [bands]int8
	weightsAbove, weightsBelow [bands - 1]float32
}

// bark converts a frequency to the Bark scale, which has steps of the same size for the ear.
//
// Parameters:
//   - frequency: the frequency in Hz.
func bark(frequency float64) float64 {
	r := frequency / 7500
	return float64(3.5*libm.Atan2(r*r, 1)) + float64(13*libm.Atan2(frequency*0.00076, 1))
}

// newMasking calculates the tables for a sample rate.
//
// Parameters:
//   - rate: the sample rate.
func newMasking(rate int) (m masking) {
	const step, distance = 0.5, 0.5
	scale, limit := float64(rate)/(coefficients*4), float64(float64(rate)*0.5)
	var low, middle, high [bands]float64
	last := 0.0
	for i := range bands {
		frequency := float64(float64(bandStarts[i]+bandStarts[i+1]-1) * scale)
		position := bark(frequency)
		if i > 0 {
			m.weightsAbove[i-1] = float32(libm.Exp10(-1.0 * (position - last)))
			m.weightsBelow[i-1] = float32(libm.Exp10(-2.7 * (position - last)))
		}
		last, middle[i] = position, frequency
		// Find the nearest steps with the distance. The search does not go farther than the first step after the limits.
		at := func(n int) float64 { return frequency + float64(step*float64(n)) }
		most := int(math.Ceil((limit - frequency) / step))
		high[i] = at(sort.Search(most, func(n int) bool { return bark(at(n)) > position+distance }))
		most = int(math.Ceil(frequency / step))
		low[i] = at(-sort.Search(most, func(n int) bool { return bark(at(-n)) <= position-distance }))
	}
	for i := range bands {
		j := bands - 1
		for j > 0 && high[i] <= middle[j] {
			j--
		}
		m.ends[i] = int8(j + 1)
		for j = 0; j < bands && low[i] >= middle[j]; j++ {
		}
		m.starts[i] = int8(j - 1)
	}
	return m
}

// channel is the state of one channel.
type channel struct {
	needsReset bool
	levels     [bands]float32 // The levels of the last block.
	logs       [bands]float32 // The logarithms of the levels.
	factors    [bands]float32 // The factors for the coefficients. As in FFmpeg, blocks with formatRaw do not change them.
	codes      [bands]int     // The codes of the levels.
	widths     [bands]int     // The number of coefficients. Zero shows that a band is silent.
	hasSkips   [bands]bool    // The block tells which coefficients of the band are zero.
	needs      [bands]float32 // The number of bits that a band needs, multiplied by 2.
	bandBits   [bands]int     // The number of bits for each coefficient of a band.
	bits       [coefficients]int
	isSkipped  [coefficients]bool
	last       [coefficients / 2]float32 // The second half of the last output of the transform.
}

// decoder decodes the blocks of a stream.
type decoder struct {
	audiodec.Base
	masking
	isIAC        bool
	books        [4][4]*bitio.VLC
	transform    *tx.Transform[float32]
	window       [coefficients]float32
	channels     [mostChannels]channel
	coefficients [coefficients]float32
	output       [coefficients]float32
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: not used.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleFloatPlanar), isIAC: stream.ID == "iac", books: books()}
	d.masking = masking{spreadEnds, spreadStarts, weightsAbove, weightsBelow}
	if d.isIAC {
		if stream.SampleRate > mostRate {
			return nil, avutil.ErrUnsupported
		}
		d.masking = newMasking(stream.SampleRate)
	} else {
		d.Stream.Layout = avutil.DefaultLayout(1)
	}
	if n := d.Channels(); n < 1 || n > mostChannels {
		return nil, audiodec.ErrChannels
	}
	d.Flush()
	audiodsp.SineWindow(d.window[:])
	for i, v := range d.window {
		d.window[i] = float32(float64(v) * math.Sqrt2)
	}
	var err error
	d.transform, err = tx.New[float32](tx.MDCT, coefficients, true, 1.0/16384, 0)
	return d, err
}

// Flush implements [avcodec.Flusher].
func (d *decoder) Flush() {
	for i := range d.channels {
		d.channels[i].needsReset = true
	}
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.decode)
}

// decode decodes the blocks of all channels.
//
// Parameters: refer to [audiodec.FrameFunc].
func (d *decoder) decode(data []byte) (used int, err error) {
	if len(data) < blockSize*d.Channels() {
		return 0, audiodec.ErrPacket
	}
	planes := audiodec.Planes[float32](d.NewFrame(coefficients))
	for i, samples := range planes {
		var block [blockSize]byte // The bytes in each 16-bit word have the opposite order.
		for j := range block {
			block[j] = data[used+j^1]
		}
		used += blockSize
		r := bitio.NewReader(block[:])
		if !d.decodeBlock(&d.channels[i], &r) {
			d.Discard()
			return 0, audiodec.ErrPacket
		}
		d.transform.Real(d.output[:], d.coefficients[:], 1)
		last := d.channels[i].last[:]
		audiodsp.Overlap.Best(samples, last, d.output[:len(last)], d.window[:])
		copy(last, d.output[len(last):])
	}
	if len(planes) == 2 {
		audiodsp.Butterfly.Best(planes[0], planes[1])
	}
	return used, nil
}

// decodeBlock reads the coefficients of a block.
//
// Parameters:
//   - c: the channel.
//   - r: the bits.
func (d *decoder) decodeBlock(c *channel, r *bitio.Reader) bool {
	if r.Bits(9)&0x18 != 0 {
		return false
	}
	format := int(r.Bits(3))
	if format&formatReset != 0 || c.needsReset {
		for i := range c.levels {
			c.levels[i] = 1
		}
		c.needsReset = false
	}
	table := int(r.Bits(1))
	last := c.levels
	if format&formatRaw != 0 {
		c.readRawLevels(r)
	} else {
		c.readLevels(r, format, &d.books[format>>1])
	}
	for _, v := range c.levels {
		if v > math.MaxInt32 {
			c.levels = last
			return false
		}
	}
	var masked [bands]float32 // The level below which the ear does not hear a band.
	for i := range bands {
		c.widths[i], c.hasSkips[i] = bandStarts[i+1]-bandStarts[i], false
		masked[i] = 1
		c.needs[i] = c.logs[i] * 2
	}
	if format&formatRaw == 0 {
		for i := range bands {
			if c.codes[i] == silentLevel {
				c.widths[i] = 0
			}
			c.hasSkips[i] = i < bands-1 && c.widths[i] != 0 && r.Flag()
		}
		d.maskBands(c, &masked)
	}

	free := blockBits
	if format&formatFixed != 0 {
		for i := range fixedBands {
			c.bandBits[i] = fixedBits
			if i > 0 && format&formatRaw == 0 && c.codes[i] == silentLevel {
				c.bandBits[i] = 0
			}
			for j := bandStarts[i]; j < bandStarts[i+1]; j++ {
				c.bits[j] = c.bandBits[i]
				free -= c.bandBits[i]
			}
		}
	}
	if d.isIAC {
		if c.widths[bands-1] != 0 {
			free--
		}
		if format&formatFixed == 0 {
			free -= 16
		}
	}
	if free -= r.Position(); !c.allocateBits(&masked, format, free, table) {
		c.needsReset = true
		return false
	}
	c.isSkipped = [coefficients]bool{}
	if format&formatRaw == 0 {
		c.readSkips(r)
	}
	c.readCoefficients(r, format, &d.coefficients)
	return true
}

// readRawLevels reads the levels of a block with formatRaw.
//
// Parameters:
//   - r: the bits.
func (c *channel) readRawLevels(r *bitio.Reader) {
	first := int(r.Bits(5))
	level := float32(firstVolume / libm.Exp2(float64(r.Bits(7))*firstStep))
	log := libm.Log232(level)
	c.levels[first], c.logs[first] = level, log
	for i := range bands {
		if i == first {
			continue
		}
		code := float64(r.Bits(4))
		c.levels[i] = level * libm.Pow32(10, float32(-code*rawStep))
		c.logs[i] = float32(float64(log) - float64(rawStepLog*code))
	}
}

// readLevels reads levels that have variable-length codes.
//
// Parameters:
//   - r: the bits.
//   - format: the format of the block.
//   - books: the codes.
func (c *channel) readLevels(r *bitio.Reader, format int, books *[4]*bitio.VLC) {
	isFirst := format&formatReset != 0
	for i := range c.codes {
		if i == 0 && isFirst {
			c.codes[i] = int(r.Bits(7))
			continue
		}
		code := int(r.VLC(books[bookSelectors[format>>1][i]]))
		if code == longLevel {
			code += int(r.Bits(4))
		}
		c.codes[i] = code
	}
	if !isFirst {
		for i, code := range c.codes {
			if code < silentLevel {
				c.levels[i] *= powers[8+code]
				c.logs[i] = float32(float64(float64(code-7)*levelStep) + float64(c.logs[i]))
			}
		}
		return
	}
	level := float32(firstVolume / libm.Exp2(float64(c.codes[0])*firstStep))
	log := libm.Log232(level)
	c.levels[0], c.logs[0] = level, log
	for i := 1; i < bands; i++ {
		change := c.codes[i]
		switch {
		case change == silentLevel:
			c.levels[i], c.logs[i] = 1, 0
			continue
		case change < longLevel:
			change -= 7
		case change <= 24:
			change -= 32
		default:
			change -= 16
		}
		level *= powers[15+change]
		log = float32(float64(log) + float64(levelStep*float64(change)))
		c.levels[i], c.logs[i] = level, log
	}
}

// maskBands calculates how much the bands mask each other.
//
// Parameters:
//   - c: the channel.
//   - masked: the function writes the level that masks each band here.
func (d *decoder) maskBands(c *channel, masked *[bands]float32) {
	const quietest = float32(1e-30)
	var energies, ends, starts [bands]float32
	clear(masked[:])
	for i, width := range c.widths {
		if width == 0 {
			c.needs[i] = -30000
			continue
		}
		energy := float32(float64(float32(width)*(c.levels[i]*c.levels[i])) * 0.01)
		if energy > quietest {
			energies[i] = energy
		}
	}
	for i, energy := range energies {
		j := i
		for ; j < int(d.ends[i]); j++ {
			masked[j] += energy
		}
		ends[j-1] += energy
	}
	sum := float32(0)
	for i := 1; i < bands; i++ {
		sum = float32((ends[i-1] + sum) * d.weightsAbove[i-1])
		masked[i] += sum
	}
	for i, energy := range energies {
		j := i - 1
		for ; j > int(d.starts[i]); j-- {
			masked[j] += energy
		}
		starts[j+1] += energy
	}
	sum = 0
	for i := bands - 2; i >= 0; i-- {
		sum = float32((starts[i+1] + sum) * d.weightsBelow[i])
		masked[i] += sum
	}
}

// allocateBits calculates the number of bits for each coefficient.
//
// Parameters:
//   - masked: the level that masks each band.
//   - format: the format of the block.
//   - free: the number of bits that remain in the block.
//   - table: the index in the table of priorities.
func (c *channel) allocateBits(masked *[bands]float32, format, free, table int) bool {
	if free < 0 {
		return false
	}
	loudest := float32(0)
	for _, v := range c.levels {
		loudest = max(loudest, v)
	}
	loudest *= 0.25
	for i := range bands - 1 {
		if masked[i] <= 0 {
			return false
		}
		c.needs[i] -= libm.Log232(masked[i])
	}
	c.needs[bands-1] = smallest
	for i := range bands {
		index := 0
		if c.widths[i] == 0 {
			index = 2
		}
		index *= 2
		if c.levels[i] < loudest {
			index++
		}
		c.needs[i] += priorities[2*index+table]
	}
	first := 0 // The first band that does not have a fixed number of bits.
	if format&formatFixed != 0 {
		first = fixedBands
		for i := range first {
			c.needs[i] = smallest
		}
	}
	used, ok := c.estimateBits(first, free)
	if !ok {
		return false
	}
	for i := first; i < bands; i++ {
		for j := bandStarts[i]; j < bandStarts[i+1]; j++ {
			c.bits[j] = c.bandBits[i]
		}
	}
	c.addBits(free-used, func(int) bool { return true })
	c.removeBits(first, used-free)
	return true
}

// estimateBits calculates the number of bits for each band. The sum is near the number of bits that are free.
//
// Parameters:
//   - first: the first band.
//   - free: the number of bits that remain in the block.
func (c *channel) estimateBits(first, free int) (used int, ok bool) {
	const tolerance = 8
	count, sum := 0, float32(0)
	for i := first; i < bands-1; i++ {
		count += c.widths[i]
		sum += float32(float32(c.widths[i]) * c.needs[i])
	}
	if count == 0 {
		return 0, false
	}
	c.widths[bands-1] = 0
	offset := float32((float64(sum*0.5) - float64(free)) / float64(count))
	turns, direction := 0, 1
	for i := range bands / 2 {
		if difference := used - free; difference >= -tolerance && difference <= tolerance {
			break
		}
		used, count = 0, 0
		for j := first; j < bands; j++ {
			n := 0
			if v := float32(float64(c.needs[j]*0.5) - float64(offset) + 0.5); v > 0 {
				n = int(min(v, mostBits))
			}
			if n > 0 {
				count += c.widths[j]
			}
			c.bandBits[j] = n
			used += c.widths[j] * n
		}
		last := direction
		direction = 1
		if free < used {
			direction = -1
		}
		if i > 0 && last != direction {
			turns++
		}
		offset += float32(used-free) / float32((turns+1)*count)
	}
	return used, true
}

// addBits gives more bits to the bands that need them most.
//
// Parameters:
//   - count: the number of bits to add. If it is not positive, the function does nothing.
//   - canAdd: tells if a coefficient can get one more bit.
func (c *channel) addBits(count int, canAdd func(i int) bool) {
	if count <= 0 {
		return
	}
	var needs [bands]float32
	for i, n := range c.bandBits {
		needs[i] = smallest
		if n != mostBits {
			needs[i] = float32(float64(float32(n*-2)+c.needs[i]) - 0.415)
		}
	}
	for count > 0 {
		best, highest := 0, float32(smallest)
		for i, v := range needs {
			if v > highest {
				best, highest = i, v
			}
		}
		if highest <= smallest {
			return
		}
		needs[best] -= 2
		if c.bandBits[best]++; c.bandBits[best] == mostBits {
			needs[best] = smallest
		}
		for i := bandStarts[best]; i < bandStarts[best+1] && count > 0; i++ {
			if canAdd(i) {
				c.bits[i]++
				count--
			}
		}
	}
}

// removeBits removes bits from the bands that need them least.
//
// Parameters:
//   - first: the first band from which the function can remove bits.
//   - count: the number of bits to remove.
func (c *channel) removeBits(first, count int) {
	var needs [bands]float32
	for i, n := range c.bandBits {
		needs[i] = largest
		if n != 0 && i >= first {
			needs[i] = float32(float64(float32(n*-2)+c.needs[i]) + 1.585)
		}
	}
	for count > 0 {
		best, lowest := 0, float32(1e10)
		for i, v := range needs {
			if v < lowest {
				best, lowest = i, v
			}
		}
		needs[best] = lowest + 2
		if c.bandBits[best]--; c.bandBits[best] == 0 {
			needs[best] = largest
		}
		for i := bandStarts[best]; i < bandStarts[best+1] && count > 0; i++ {
			if c.bits[i] > 0 {
				c.bits[i]--
				count--
			}
		}
	}
}

// readSkips reads which coefficients are zero. The other coefficients get the bits of these coefficients.
//
// Parameters:
//   - r: the bits.
func (c *channel) readSkips(r *bitio.Reader) {
	c.factors = c.levels
	free := 0
	for i, hasSkips := range c.hasSkips {
		if !hasSkips {
			continue
		}
		bits, skipped := c.bits[bandStarts[i]:bandStarts[i+1]], c.isSkipped[bandStarts[i]:bandStarts[i+1]]
		size, sum := len(bits), 0
		for _, n := range bits {
			sum += n
		}
		if size*3/2 > sum && sum > 0 {
			free -= readSkipPairs(r, skipped)
		} else {
			for j := range skipped {
				skipped[j] = r.Flag()
			}
			free -= size
		}
		remaining := size
		for j, v := range skipped {
			if v {
				remaining--
				free += bits[j]
				bits[j] = 0
			}
		}
		if remaining > 0 {
			c.factors[i] *= squareRoot(size) / squareRoot(remaining)
		}
	}
	c.addBits(free, func(i int) bool { return !c.isSkipped[i] && c.bits[i] < mostBits })
}

// squareRoot returns the square root of a number.
//
// Parameters:
//   - n: the number.
func squareRoot(n int) float32 { return float32(math.Sqrt(float64(n))) }

// readSkipPairs reads the flags of a band. There is one code for two coefficients. It returns the number of
// bits of the codes. This includes bits after the end of the block.
//
// Parameters:
//   - r: the bits.
//   - skipped: the function writes the flags here.
func readSkipPairs(r *bitio.Reader, skipped []bool) (used int) {
	i := 0
	for ; i+1 < len(skipped); i += 2 {
		switch {
		case !r.Flag():
			skipped[i], skipped[i+1] = true, true
			used++
		case r.Flag():
			skipped[i], skipped[i+1] = false, true
			used += 2
		default:
			skipped[i], skipped[i+1] = !r.Flag(), false
			used += 3
		}
	}
	if i < len(skipped) {
		skipped[i] = r.Flag()
		used++
	}
	return used
}

// readCoefficients reads the coefficients.
//
// Parameters:
//   - r: the bits.
//   - format: the format of the block.
//   - dst: the function writes the coefficients here.
func (c *channel) readCoefficients(r *bitio.Reader, format int, dst *[coefficients]float32) {
	table := (format & formatFixed) >> 1
	for i, factor := range c.factors {
		small := table
		if c.hasSkips[i] {
			small += 2
		}
		for j := bandStarts[i]; j < bandStarts[i+1]; j++ {
			dst[j] = 0
			n := c.bits[j]
			if n <= 0 || c.isSkipped[j] {
				continue
			}
			code := 0
			if (c.hasSkips[i] || c.widths[i] != 0) && r.Position()+n <= blockBits {
				code = int(r.Bits(n))
			}
			middle := 1 << (n - 1)
			isNegative := code < middle
			index := code - middle
			if isNegative {
				index = middle - 1 - code
			}
			var v float32
			if n >= 4 {
				v = largeValues[table][index+middle-8]
			} else {
				v = smallValues[small][index+middle-1]
			}
			if isNegative {
				v = -v
			}
			dst[j] = v * factor
		}
	}
}
