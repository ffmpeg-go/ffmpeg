// WMA compatible decoder
// Copyright (c) 2002 The FFmpeg Project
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

// Ported to Go from libavcodec/wmadec.c in FFmpeg 9.1.

// Package wma contains the decoders for Windows Media Audio.
package wma

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/aac"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	audiodec.Register(
		audiodec.Codec{Name: "wmav1", LongName: "Windows Media Audio 1", New: newDecoder},
		audiodec.Codec{Name: "wmav2", LongName: "Windows Media Audio 2", New: newDecoder},
		audiodec.Codec{Name: "wmapro", LongName: "Windows Media Audio 9 Professional", New: newProDecoder},
		audiodec.Codec{Name: "wmalossless", LongName: "Windows Media Audio Lossless", New: newLosslessDecoder},
		audiodec.Codec{Name: "xma1", LongName: "Xbox Media Audio 1", New: newXMADecoder},
		audiodec.Codec{Name: "xma2", LongName: "Xbox Media Audio 2", New: newXMADecoder},
	)
}

const (
	maxChannels       = 2
	largestSuperframe = 32768 // The largest number of bytes of a frame.
	firstExponent     = 60    // The index of the exponent 0 in the table powers.
)

// errBlock is the error for incorrect data in a block.
var errBlock = fmt.Errorf("incorrect WMA block: %w", avutil.ErrInvalidData)

// gainBook has the codes for the difference between the noise of two bands.
var gainBook = func() *bitio.VLC {
	var symbols, lengths []int8
	for _, code := range gainCodes {
		symbols, lengths = append(symbols, code[0]-18), append(lengths, code[1])
	}
	return bitio.MustVLC(9, bitio.CodesFromLengths(lengths, symbols))
}()

// channel has the state of a channel.
type channel struct {
	isCoded         bool // The present block has data for this channel.
	hasExponents    bool // The stream had exponents before.
	exponentSize    int  // The index of the size of the block for which the exponents are.
	exponents       [largestBlock]float32
	largestExponent float32
	highBands       [len(audiodsp.CriticalFrequencies)]highBand
	coefficients    [largestBlock]float32
	output          [2 * largestBlock]float32 // The present frame, and the part of the next frame that is not complete.
}

// highBand has the information about noise in one band.
type highBand struct {
	isNoise bool
	level   int // The power of the noise in dB.
}

// decoder converts packets to frames.
type decoder struct {
	audiodec.Base
	*layout
	hasReservoir bool // A packet can have the first part of the next frame.
	hasCodes     bool // The exponents have variable-length codes. If not, they come from line spectral pairs.
	isVariable   bool // A frame can have more than one block.
	curve        curve

	channels     [maxChannels]channel
	isJoint      bool // The channels are the sum and the difference.
	noiseIndex   int
	previousSize int // The indexes of the sizes of three blocks in turn.
	size         int
	nextSize     int
	needsSizes   bool // The next block has all three sizes.
	isFinished   bool // The decoder gave the last frame.

	saved       [largestSuperframe]byte // The start of a frame, from the packets before this one.
	savedSize   int
	savedOffset int // The number of bits before the frame.

	transformed [2 * largestBlock]float32
	values      [maxChannels][largestBlock]float32 // The coefficients before the exponents.
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleFloatPlanar), needsSizes: true}
	version, header := 2, stream.Extradata
	var flags uint32
	if stream.ID == "wmav1" {
		version = 1
		if len(header) >= 4 {
			flags = uint32(binary.LittleEndian.Uint16(header[2:]))
		}
	} else if len(header) >= 6 {
		flags = uint32(binary.LittleEndian.Uint16(header[4:]))
	}
	d.hasCodes, d.hasReservoir, d.isVariable = flags&1 != 0, flags&2 != 0, flags&4 != 0
	if version == 2 && len(header) >= 8 && flags == 0xd {
		d.isVariable = false // Some files have an incorrect flag.
	}
	channels := d.Channels()
	if channels < 1 || channels > maxChannels || stream.BlockAlign <= 0 || stream.BitRate <= 0 || stream.SampleRate <= 0 ||
		stream.SampleRate > 50000 {
		return nil, audiodec.ErrHeader
	}
	var err error
	d.layout, err = newLayout(version, stream.SampleRate, channels, stream.BitRate, flags, d.hasCodes, d.isVariable)
	if err != nil {
		return nil, err
	}
	if !d.hasCodes {
		d.curve = newCurve(d.frameSamples())
	}
	for i := range d.channels {
		d.channels[i].largestExponent = 1
	}
	return d, nil
}

// frameSamples returns the number of samples in a frame.
func (d *decoder) frameSamples() int { return 1 << d.frameBits }

// Delay implements [avcodec.Delayer].
func (d *decoder) Delay() int { return 2 * d.frameSamples() }

// Flush removes the effect of the packets before the next one.
func (d *decoder) Flush() { d.savedSize, d.savedOffset, d.isFinished = 0, 0, false }

// Decode makes a frame from each packet, and one more after the last packet.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet != nil {
		return d.Run(packet, emit, d.decodePacket)
	}
	if d.isFinished {
		return nil
	}
	for ch, dst := range audiodec.Planes[float32](d.NewFrame(d.frameSamples())) {
		copy(dst, d.channels[ch].output[:d.frameSamples()])
	}
	d.savedSize, d.isFinished = 0, true
	return d.Send(emit, avutil.NoTimestamp, 0)
}

// decodePacket decodes all frames that end in a packet.
//
// Parameters:
//   - data: the packet.
func (d *decoder) decodePacket(data []byte) (used int, err error) {
	size := d.Stream.BlockAlign
	if len(data) < size {
		return 0, audiodec.ErrPacket
	}
	data = data[:size]
	r := bitio.NewReader(data)
	if !d.hasReservoir {
		if err := d.decodeFrames(&r, d.planes(1)); err != nil {
			d.savedSize = 0
			return 0, err
		}
		return size, nil
	}

	r.Skip(4)
	count := int(r.Bits(4))
	if d.savedSize <= 0 {
		count--
	}
	if count <= 0 {
		if count < 0 || r.Left() <= 8 {
			return 0, audiodec.ErrPacket
		}
		return size, d.saveAll(data[1:])
	}

	planes := d.planes(count)
	offsetSize := d.offsetBits + 3
	offset := int(r.Bits(offsetSize))
	if offset > r.Left() {
		d.savedSize = 0
		return 0, audiodec.ErrPacket
	}
	if d.savedSize > 0 {
		whole := (offset + 7) / 8
		if d.savedSize+whole > largestSuperframe {
			d.savedSize = 0
			return 0, audiodec.ErrPacket
		}
		end := d.savedSize
		for left := offset; left > 0; left -= 8 {
			n := min(left, 8)
			d.saved[end] = byte(r.Bits(n) << (8 - n))
			end++
		}
		saved := bitio.NewReader(d.saved[:end])
		saved.Skip(d.savedOffset)
		if err := d.decodeFrames(&saved, planes[:1]); err != nil {
			d.savedSize = 0
			return 0, err
		}
		planes = planes[1:]
	}
	position := 8 + offsetSize + offset
	if position >= largestSuperframe*8 || position > size*8 {
		return 0, audiodec.ErrPacket
	}
	r.SetPosition(position)
	d.needsSizes = true
	if err := d.decodeFrames(&r, planes); err != nil {
		d.savedSize = 0
		return 0, err
	}
	end := r.Position()
	d.savedOffset = end & 7
	if end/8 > size || size-end/8 > largestSuperframe {
		d.savedSize = 0
		return 0, audiodec.ErrPacket
	}
	d.savedSize = copy(d.saved[:], data[end/8:])
	return size, nil
}

// saveAll keeps a packet that does not have the end of a frame.
//
// Parameters:
//   - data: the packet after its first byte.
func (d *decoder) saveAll(data []byte) error {
	if d.savedSize+len(data) > largestSuperframe {
		d.savedSize = 0
		return audiodec.ErrPacket
	}
	copy(d.saved[d.savedSize:], data)
	d.savedSize += 8 * len(data) // FFmpeg adds the number of bits, not bytes. Thus the next packet usually gives an error.
	return nil
}

// planes prepares a frame, and returns the memory for each group of samples.
//
// Parameters:
//   - count: the number of groups.
func (d *decoder) planes(count int) (list [][maxChannels][]float32) {
	size := d.frameSamples()
	list = make([][maxChannels][]float32, count)
	for ch, samples := range audiodec.Planes[float32](d.NewFrame(count * size)) {
		for i := range list {
			list[i][ch] = samples[i*size:][:size]
		}
	}
	return list
}

// decodeFrames decodes frames that come one after the other.
//
// Parameters:
//   - r: the data.
//   - planes: the memory for the samples of each frame.
func (d *decoder) decodeFrames(r *bitio.Reader, planes [][maxChannels][]float32) error {
	size := d.frameSamples()
	for _, frame := range planes {
		for position := 0; position < size; {
			if err := d.readSizes(r); err != nil {
				return err
			}
			block := 1 << d.sizes[d.size].bits
			if position+block > size {
				return errBlock
			}
			if err := d.decodeBlock(r, position); err != nil {
				return err
			}
			position += block
		}
		for ch := range d.Channels() {
			output := &d.channels[ch].output
			copy(frame[ch], output[:size])
			copy(output[:size], output[size:])
		}
	}
	return nil
}

// readSizes finds the size of the present block and of the blocks before and after it.
//
// Parameters:
//   - r: the data.
func (d *decoder) readSizes(r *bitio.Reader) error {
	if !d.isVariable {
		return nil
	}
	n := bits.Len(uint(len(d.sizes) - 1))
	read := func(size *int) bool {
		v := int(r.Bits(n))
		if v >= len(d.sizes) {
			return false
		}
		*size = v
		return true
	}
	if d.needsSizes {
		d.needsSizes = false
		if !read(&d.previousSize) || !read(&d.size) {
			return errBlock
		}
	} else {
		d.previousSize, d.size = d.size, d.nextSize
	}
	if !read(&d.nextSize) {
		return errBlock
	}
	return nil
}

// decodeBlock decodes one block and adds it to the output.
//
// Parameters:
//   - r: the data.
//   - position: the position of the block in the frame.
func (d *decoder) decodeBlock(r *bitio.Reader, position int) error {
	channels := d.channels[:d.Channels()]
	size := &d.sizes[d.size]
	if len(channels) == 2 {
		d.isJoint = r.Flag()
	}
	hasData := false
	for i := range channels {
		channels[i].isCoded = r.Flag()
		hasData = hasData || channels[i].isCoded
	}
	if hasData {
		if err := d.readBlock(r, channels, size); err != nil {
			return err
		}
	}

	block := 1 << size.bits
	output := d.transformed[:2*block]
	start := d.frameSamples()/2 + position - block/2
	for i := range channels {
		c := &channels[i]
		if c.isCoded {
			size.transform.Real(output, c.coefficients[:block], 1)
		} else if !(d.isJoint && i == 1) { // If only the sum has data, the two channels are the same.
			clear(output)
		}
		d.addBlock(c.output[start:][:2*block], output)
	}
	return nil
}

// readBlock reads the coefficients of a block.
//
// Parameters:
//   - r: the data.
//   - channels: the channels.
//   - size: the parameters for the size of the block.
func (d *decoder) readBlock(r *bitio.Reader, channels []channel, size *blockSize) error {
	const longGain = 127 // The next number is also a part of the gain.
	block := 1 << size.bits
	gain := 1
	for more := true; more; {
		if r.Left() < 7 {
			return errBlock
		}
		v := int(r.Bits(7))
		gain += v
		more = v == longGain
	}

	var counts [maxChannels]int
	for i := range channels {
		counts[i] = size.end - d.start
	}
	if d.hasNoise {
		for i := range channels {
			if c := &channels[i]; c.isCoded {
				for j, width := range size.highBands {
					if c.highBands[j].isNoise = r.Flag(); c.highBands[j].isNoise {
						counts[i] -= width
					}
				}
			}
		}
		for i := range channels {
			if channels[i].isCoded {
				channels[i].readNoise(r, len(size.highBands))
			}
		}
	}

	if d.size == 0 || r.Flag() {
		for i := range channels {
			if c := &channels[i]; c.isCoded {
				if err := d.readExponents(r, c, size); err != nil {
					return err
				}
				c.exponentSize, c.hasExponents = d.size, true
			}
		}
	}
	for i := range channels {
		if channels[i].isCoded && !channels[i].hasExponents {
			return errBlock
		}
	}

	scale := float32(1 / float64(block/2))
	if d.version == 1 {
		scale = float32(float64(scale) * math.Sqrt(float64(block/2)))
	}
	levelBits := gainBits(gain)
	escape := func(r *bitio.Reader) (zeros int, level int32, err error) {
		level = int32(r.Bits(levelBits))
		return int(r.Bits(d.frameBits)), level, nil
	}
	var values [maxChannels][]float32
	for i := range channels {
		if c := &channels[i]; c.isCoded {
			values[i] = d.values[i][:block]
			clear(values[i])
			book := d.books[0]
			if i == 1 && d.isJoint {
				book = d.books[1]
			}
			if err := book.read(r, values[i], 0, counts[i], escape); err != nil {
				return err
			}
		}
		if d.version == 1 && len(channels) == 2 {
			r.Align()
		}
	}
	for i := range channels {
		if c := &channels[i]; c.isCoded {
			factor := float32(libm.Exp10(float64(gain)*0.05)/float64(c.largestExponent)) * scale
			if d.hasNoise {
				d.scaleWithNoise(c, size, values[i], factor, scale)
			} else {
				d.scale(c, size, values[i][:counts[i]], factor)
			}
		}
	}

	if d.isJoint && channels[1].isCoded {
		if !channels[0].isCoded {
			clear(channels[0].coefficients[:block])
			channels[0].isCoded = true
		}
		audiodsp.Butterfly.Best(channels[0].coefficients[:block], channels[1].coefficients[:block])
	}
	return nil
}

// gainBits returns the number of bits of a coefficient that has no code.
//
// Parameters:
//   - gain: the gain of the block.
func gainBits(gain int) int {
	switch {
	case gain < 15:
		return 13
	case gain < 32:
		return 12
	case gain < 40:
		return 11
	case gain < 45:
		return 10
	default:
		return 9
	}
}

// readNoise reads the power of the bands with noise.
//
// Parameters:
//   - r: the data.
//   - count: the number of high bands.
func (c *channel) readNoise(r *bitio.Reader, count int) {
	level, isFirst := 0, true
	for i := range c.highBands[:count] {
		b := &c.highBands[i]
		if !b.isNoise {
			continue
		}
		if isFirst {
			level, isFirst = int(r.Bits(7))-19, false
		} else {
			level += int(r.VLC(gainBook))
		}
		b.level = level
	}
}

// readExponents reads the exponents of a channel.
//
// Parameters:
//   - r: the data.
//   - c: the channel.
//   - size: the parameters for the size of the block.
func (d *decoder) readExponents(r *bitio.Reader, c *channel, size *blockSize) error {
	const (
		firstVersion2 = 36
		codeZero      = 60 // The symbol for no difference.
	)
	exponents := c.exponents[:1<<size.bits]
	if !d.hasCodes {
		var pairs [10]float32
		for i := range pairs {
			n := 4
			if i == 0 || i >= 8 {
				n = 3
			}
			pairs[i] = curveValues[i][r.Bits(n)]
		}
		c.largestExponent = d.curve.exponents(exponents, &pairs)
		return nil
	}
	last := firstVersion2
	c.largestExponent = 0
	for i := 0; len(exponents) > 0; i++ {
		if i == 0 && d.version == 1 {
			last = int(r.Bits(5)) + 10
		} else {
			last += int(r.VLC(aac.ScaleBook())) - codeZero
		}
		if last < -firstExponent || last+firstExponent >= len(powers) || i >= len(size.bands) {
			return errBlock
		}
		v := powers[last+firstExponent]
		c.largestExponent = max(c.largestExponent, v)
		width := min(max(size.bands[i], 1), len(exponents))
		for j := range exponents[:width] {
			exponents[j] = v
		}
		exponents = exponents[width:]
	}
	return nil
}

// scale multiplies the coefficients by the exponents.
//
// Parameters:
//   - c: the channel.
//   - size: the parameters for the size of the block.
//   - values: the coefficients.
//   - factor: the gain of the block.
func (d *decoder) scale(c *channel, size *blockSize, values []float32, factor float32) {
	dst := c.coefficients[:1<<size.bits]
	clear(dst)
	dst = dst[d.start:]
	for i, v := range values {
		dst[i] = v * c.exponents[i<<d.size>>c.exponentSize] * factor
	}
}

// addBlock multiplies the samples of a block by the window. Then it adds the first half to the output, and writes the second half
// to the output.
//
// Parameters:
//   - dst: the output.
//   - src: the samples.
func (d *decoder) addBlock(dst, src []float32) {
	block := len(src) / 2
	window := d.sizes[max(d.size, d.previousSize)].window // The shorter of the two blocks gives the window.
	start := (block - len(window)) / 2
	out, in := dst[start:][:len(window)], src[start:][:len(window)]
	for i, w := range window {
		out[i] += float32(in[i] * w)
	}
	copy(dst[start+len(window):block], src[start+len(window):block])

	dst, src = dst[block:], src[block:]
	window = d.sizes[max(d.size, d.nextSize)].window
	start = (block - len(window)) / 2
	copy(dst[:start], src)
	out, in = dst[start:][:len(window)], src[start:][:len(window)]
	for i := range out {
		out[i] = in[i] * window[len(window)-1-i]
	}
	clear(dst[start+len(window):])
}

// nextNoise returns the values of the noise in turn.
func (d *decoder) nextNoise() float32 {
	v := d.noise[d.noiseIndex]
	d.noiseIndex = (d.noiseIndex + 1) % noiseSize
	return v
}

// scaleWithNoise multiplies the coefficients by the exponents, and adds noise.
//
// Parameters:
//   - c: the channel.
//   - size: the parameters for the size of the block.
//   - values: the coefficients.
//   - factor: the gain of the block.
//   - scale: the gain of the transform.
func (d *decoder) scaleWithNoise(c *channel, size *blockSize, values []float32, factor, scale float32) {
	shift := func(i int) int { return i << d.size >> c.exponentSize }
	dst := c.coefficients[:1<<size.bits]
	for i := range d.start {
		dst[i] = d.nextNoise() * c.exponents[shift(i)] * factor
	}

	// The power of the noise is relative to the power of the last band with noise.
	var powers [len(c.highBands)]float32
	last := 0
	position := shift(size.highStart)
	for i, width := range size.highBands {
		if c.highBands[i].isNoise {
			sum := float32(0)
			for j := range width {
				v := c.exponents[position+shift(j)]
				sum += float32(v * v)
			}
			powers[i], last = sum/float32(width), i
		}
		position += shift(width)
	}

	position = shift(d.start)
	dst = dst[d.start:]
	for i := -1; i < len(size.highBands); i++ {
		width := size.highStart - d.start
		isNoise := false
		if i >= 0 {
			width, isNoise = size.highBands[i], c.highBands[i].isNoise
		}
		if isNoise {
			gain := float32(math.Sqrt(float64(powers[i] / powers[last])))
			gain = float32(float64(gain) * libm.Exp10(float64(c.highBands[i].level)*0.05))
			gain = gain / float32(c.largestExponent*d.noiseLevel) * scale
			for j := range width {
				dst[j] = d.nextNoise() * c.exponents[position+shift(j)] * gain
			}
		} else {
			for j, v := range values[:width] {
				dst[j] = (v + d.nextNoise()) * c.exponents[position+shift(j)] * factor
			}
			values = values[width:]
		}
		position += shift(width)
		dst = dst[width:]
	}

	gain := factor * c.exponents[max(position+(-(1<<d.size))>>c.exponentSize, 0)]
	for i := range dst {
		dst[i] = d.nextNoise() * gain
	}
}
