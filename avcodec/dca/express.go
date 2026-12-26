// Copyright (C) 2016 foo86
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

// Ported to Go from libavcodec/dca_lbr.c and libavcodec/dca_lbr.h in FFmpeg 9.1.

package dca

import (
	"encoding/binary"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These numbers are the limits of DTS Express.
const (
	expressChannels    = 6 // The largest number of channels that the decoder uses.
	allExpressChannels = 32
	expressBands       = 32
	expressSamples     = 128 // The number of samples of a subband in a frame.
	expressHistory     = 8   // The number of samples from the last frame that the filters use.
	toneCount          = 512
	silent             = 56 // The amplitude code for silence.
	neutral            = 16 // The code for the factor 1 in stereoLevels.
	gridOffset         = 16 // The offset of the numbers in the third grid.
	loneSubbands       = 4  // The first subbands use only the first grid.
)

// These are the types of the header.
const (
	expressHeaderSync = 1 // The frame has no header.
	expressHeaderInit = 2
)

// These are the bits in the flags of the header.
const (
	expressHasLow       = 0x02
	expressLimitMask    = 0x1C
	expressLimitHalf    = 0x08
	expressLimitQuarter = 0x10
	expressNoLimit      = 0x14
	expressHasStereo    = 0x20 // The stream also contains a mix to stereo.
	expressHasMix       = 0x40
)

// These are the numbers of the chunks in a frame.
const (
	chunkFrame           = 0x04
	chunkFrameNoSum      = 0x06
	chunkLow             = 0x0A
	chunkScales          = 0x0E
	chunkTones           = 0x10
	chunkToneGroup       = 0x11 // There are 5 groups. The first number is for the last group.
	chunkTonesScale      = 0x16
	chunkTonesScaleGroup = 0x17
	chunkGrid            = 0x30 // There is one number for each pair of channels.
	chunkFineGrid        = 0x40
	chunkSamples1        = 0x50
	chunkSamples2        = 0x60
	chunkSizes           = 0x80 // The size has 16 bits.
	toneGroups           = 5
)

// express decodes a frame for a low bit rate. The decoder makes the subbands from quantized samples and random numbers, adds
// tones to their spectrum, and makes the samples from the spectrum.
type express struct {
	bits bitio.LittleReader

	expressFormat
	number  int // The number of the frame. It has 5 bits.
	random  int32
	indexes [expressBands]uint8 // The subband for each position in the data.

	channels [expressChannels]expressChannel
	pairs    [expressChannels / 2]expressPair

	noise     [expressBands]float32 // The level of the random numbers.
	window    []float32
	transform *tx.Transform[float32]

	tones      [toneCount]tone
	nextTone   int
	toneRanges [toneGroups][32][2]int // The first tone and the one after the last tone in each subframe.
	toneScales [6]uint8

	low struct {
		samples [64]float32
		scale   float32
		history [5][2]float32
	}
}

// expressFormat contains the properties of a stream.
type expressFormat struct {
	sampleRate int // It is zero if the decoder did not find a correct header.
	mask       int // The speakers. Each bit can represent a pair.
	hasLow     bool
	bitRate    int
	count      int // The number of channels to decode.
	total      int // The number of channels in the stream.
	size       int // The base 2 logarithm of the number of subbands in the output divided by 8.
	narrowSize int // The same number without the subbands that the encoder removed.
	subbands   int
	gridEnd    int // The first subband that has only an average in the third grid.
	monoStart  int // The first subband that can be mono.
	monoEnd    int
}

// expressChannel contains the data of a channel.
type expressChannel struct {
	expressScales
	levels     [expressBands][8]uint8     // The amplitude codes from the first and the third grid.
	stereo     [expressBands / 4][5]uint8 // The codes for stereoLevels at 5 times. The first time is the end of the last frame.
	predictors [2][3][2][8]float32        // The first index is the lowest bit of the number of the frame.
	samples    [expressBands][expressHistory + expressSamples + 2]float32
	overlap    [4 * expressBands]float32
}

// expressScales contains the scale factors of a channel in one frame. The first grid has a low resolution for the frequency.
type expressScales struct {
	present  uint32 // A bit is set for each subband that has samples.
	grid1    [12][8]uint8
	grid2    [3][64]uint8
	averages [expressBands - loneSubbands]int8
	grid3    [expressBands - loneSubbands][8]int8
	hasGrid3 uint32
}

// expressPair contains the data of a pair of channels in one frame. A pair can also have only one channel.
type expressPair struct {
	quantizers [expressBands]uint8
	sides      [expressBands]uint8 // A bit is set for each part that has a sum and a difference, or an opposite sign.
	swaps      [expressBands]uint8 // A bit is set for each part whose channels are in the opposite order.
	hasStereo  bool                // The codes for stereoLevels are present.
}

// tone is a sine wave.
type tone struct {
	line       uint8 // The nearest coefficient of the transform.
	offset     uint8 // The distance to it.
	step       uint8 // The change of the phase in each subframe.
	amplitudes [expressChannels]uint8
	phases     [expressChannels]uint8
}

// newExpress makes a decoder for DTS Express.
func newExpress() *express { return &express{random: 1} }

// flush removes the data of the last frames.
func (e *express) flush() {
	if e.sampleRate == 0 {
		return
	}
	for i := range e.channels {
		c := &e.channels[i]
		for j := range c.stereo {
			c.stereo[j] = [5]uint8{neutral, neutral, neutral, neutral, neutral}
		}
		c.predictors, c.overlap = [2][3][2][8]float32{}, [4 * expressBands]float32{}
		for j := range c.samples {
			clear(c.samples[j][:expressHistory])
		}
	}
	e.toneRanges, e.nextTone, e.number = [toneGroups][32][2]int{}, 0, 0
	e.low.history = [5][2]float32{}
}

// chunks reads the parts of a frame.
type chunks struct{ data []byte }

// bytes returns the next bytes as a number in the little-endian order. Missing bytes are zero.
//
// Parameters:
//   - n: the number of bytes.
func (c *chunks) bytes(n int) (v int) {
	for i := range n {
		if len(c.data) > 0 {
			v |= int(c.data[0]) << (8 * i)
			c.data = c.data[1:]
		}
	}
	return v
}

// next returns the number of a chunk and its data. The data can be shorter than its size.
func (c *chunks) next() (id int, data []byte) {
	id = c.bytes(1)
	size := c.bytes(1)
	if id&chunkSizes != 0 {
		size = size<<8 | c.bytes(1)
	}
	size = min(size, len(c.data))
	data, c.data = c.data[:size], c.data[size:]
	return id &^ chunkSizes, data
}

// parse reads a frame.
//
// Parameters:
//   - data: the component of the extension substream.
func (e *express) parse(data []byte) error {
	if len(data) < 5 || binary.BigEndian.Uint32(data) != syncExpress {
		return invalid("start of the DTS Express frame")
	}
	c := chunks{data[4:]}
	switch c.bytes(1) {
	case expressHeaderSync:
		if e.sampleRate == 0 {
			return invalid("order of the DTS Express frames")
		}
	case expressHeaderInit:
		if err := e.parseFormat(&c); err != nil {
			e.sampleRate = 0
			return err
		}
	default:
		return invalid("header of the DTS Express frame")
	}
	id, frame := c.next()
	switch id {
	case chunkFrame:
		frame = frame[min(2, len(frame)):] // The checksum.
	case chunkFrameNoSum:
	default:
		return invalid("type of the DTS Express frame")
	}
	e.startFrame()
	e.parseChunks(chunks{frame})
	return nil
}

// parseFormat reads the properties of the stream.
//
// Parameters:
//   - c: the data.
func (e *express) parseFormat(c *chunks) error {
	const pairLow = 1 << 3 // The bit for the low-frequency channel.
	old := e.expressFormat
	f := &e.expressFormat
	code := c.bytes(1)
	if code >= len(substreamRates) {
		return invalid("sample rate of DTS Express")
	}
	if f.sampleRate = substreamRates[code]; f.sampleRate > 48000 {
		return unsupported("a sample rate above 48000 Hz for DTS Express")
	}
	if f.mask = c.bytes(2); f.mask&7 == 0 {
		return unsupported("a DTS Express frame without a usual channel")
	}
	if c.bytes(2)&0xFF00 != 0x0800 {
		return unsupported("a new version of DTS Express")
	}
	flags := c.bytes(1)
	if flags&expressHasMix != 0 {
		return unsupported("a mix with more than two channels in DTS Express")
	}
	f.hasLow = flags&expressHasLow != 0 && f.sampleRate == 48000 // FFmpeg also supports only this sample rate.
	high := c.bytes(1)
	sourceRate := c.bytes(2) | high&0x0F<<16
	f.bitRate = c.bytes(2) | high&0xF0<<12
	f.total = CountChannels(uint32(f.mask &^ pairLow))
	f.count = min(f.total, expressChannels)

	limit := 0
	switch flags & expressLimitMask {
	case expressNoLimit:
	case expressLimitHalf:
		limit = 1
	case expressLimitQuarter:
		limit = 2
	default:
		return unsupported("this limit of the bandwidth for DTS Express")
	}
	f.size = int(rateRanges[code])
	if f.narrowSize = f.size - limit; f.narrowSize < 0 {
		return invalid("bandwidth of DTS Express")
	}
	f.subbands = 8 << f.narrowSize
	profile := 0
	switch {
	case sourceRate >= 44000*(f.total+2):
		profile = 2
	case sourceRate >= 25000*(f.total+2):
		profile = 1
	}
	bandwidth := f.sampleRate >> limit / 2
	subband := func(frequency int) int { return min(f.subbands*frequency/bandwidth, f.subbands) }
	f.gridEnd, f.monoStart, f.monoEnd = subband(thirdGridRates[profile]), subband(2000), subband(14000)

	isNew := old.sampleRate != f.sampleRate || old.size-old.narrowSize != limit
	if isNew {
		if err := e.setSampleRate(); err != nil {
			return err
		}
	}
	if flags&expressHasStereo != 0 {
		if f.total < 3 || f.total > allExpressChannels-2 {
			return invalid("number of channels in DTS Express")
		}
		// The decoder uses only the mix, because FFmpeg cannot remove it from the other channels.
		f.total, f.count, f.mask, f.hasLow = f.total+2, 2, 1<<1, false
	}
	if isNew || old.count != f.count {
		e.flush()
	}
	return nil
}

// setSampleRate calculates the values that depend on the sample rate.
func (e *express) setSampleRate() (err error) {
	scale := float32(-1.0 / (1 << 17) * math.Sqrt(float64(int(1)<<(2-e.narrowSize))))
	e.transform, err = tx.New[float32](tx.MDCT, 32<<e.size, true, float64(scale), tx.FullInverse)
	if err != nil {
		return err
	}
	e.window = make([]float32, 32<<e.size)
	for i := range e.window {
		e.window[i] = longWindow[i<<(2-e.size)]
	}

	level := 1.0
	switch rate := e.bitRate / e.total; {
	case rate < 14000:
		level = 0.85
	case rate < 32000:
		level = float64(float64(rate-14000)*(1.0/120000)) + 0.85
	}
	level *= 1.0 / math.MaxInt32
	for i := range e.noise {
		switch {
		case i < 2:
			e.noise[i] = 0
		case i < 5:
			e.noise[i] = float32(float64(i-1) * 0.25 * 0.785 * level)
		default:
			e.noise[i] = float32(0.785 * level)
		}
	}
	e.low.scale = float32(float64(int(16)<<e.size) * 0.0000078265894)
	return nil
}

// startFrame removes the values of the last frame.
func (e *express) startFrame() {
	e.number = (e.number + 1) & 31
	for i := range e.indexes {
		e.indexes[i] = 0xFF
	}
	e.pairs = [expressChannels / 2]expressPair{}
	for i := range e.channels[:e.count] {
		c := &e.channels[i]
		c.expressScales = expressScales{}
		c.predictors[e.number&1] = [3][2][8]float32{}
		for j := range c.stereo[:e.subbands/4] {
			c.stereo[j][0], c.stereo[j][4] = c.stereo[j][4], neutral
		}
	}
	e.toneScales = [6]uint8{}
	e.low.samples = [64]float32{}
	for group := range e.toneRanges {
		for i := range 1 << group {
			e.toneRanges[group][(e.number<<group+i)&31] = [2]int{e.nextTone, e.nextTone}
		}
	}
}

// parseChunks reads all chunks of a frame. An error in a chunk only removes the rest of the chunk.
//
// Parameters:
//   - c: the frame.
func (e *express) parseChunks(c chunks) {
	var low, tones []byte
	var groups [toneGroups][]byte
	tonesID := 0
	const kinds = 4 // The chunks for the grids and the samples.
	var parts [kinds][expressChannels / 2][]byte
	for len(c.data) > 0 {
		id, data := c.next()
		switch {
		case id == chunkLow:
			low = data
		case id == chunkScales, id == chunkTones, id == chunkTonesScale:
			tonesID, tones = id, data
		case id >= chunkToneGroup && id < chunkToneGroup+toneGroups:
			groups[chunkToneGroup+toneGroups-1-id] = data
		case id >= chunkTonesScaleGroup && id < chunkTonesScaleGroup+toneGroups:
			groups[chunkTonesScaleGroup+toneGroups-1-id] = data
		case id >= chunkGrid && id < chunkGrid+kinds<<4 && id&15 < len(parts[0]):
			parts[id>>4-chunkGrid>>4][id&15] = data
		}
	}

	if e.hasLow {
		e.parseLow(low)
	}
	e.parseTones(tonesID, tones)
	for i, data := range groups {
		if len(data) > 0 {
			e.bits = bitio.NewLittleReader(data)
			e.parseToneGroup(i)
		}
	}
	for i := range (e.count + 1) / 2 {
		p := e.pair(i)
		if !p.parseGrid(parts[0][i]) || !p.parseFineGrid(parts[1][i]) {
			continue
		}
		if len(parts[0][i]) > 0 && len(parts[1][i]) > 0 && len(parts[2][i]) > 0 && p.parseSamples1(parts[2][i]) {
			p.parseSamples2(parts[3][i])
		}
	}
}

// parseLow reads the samples of the low-frequency channel.
//
// Parameters:
//   - data: the chunk.
func (e *express) parseLow(data []byte) {
	e.bits = bitio.NewLittleReader(data)
	switch {
	case len(data) >= 52:
		e.readLow(24, 6, lowSteps24[:], lowIndexSteps24[:])
	case len(data) >= 35:
		e.readLow(16, 4, lowSteps16[:], lowIndexSteps16[:])
	}
}

// readLow reads the ADPCM codes of the low-frequency channel.
//
// Parameters:
//   - sampleSize: the number of bits of the first sample.
//   - codeSize: the number of bits of a code. The first bit is the sign.
//   - steps: the step sizes.
//   - changes: the change of the index of the step size for each code.
func (e *express) readLow(sampleSize, codeSize int, steps []float32, changes []int8) {
	r := &e.bits
	first := int32(r.Bits(sampleSize))
	most := int32(1)<<(sampleSize-1) - 1
	value := float32(first & most)
	if first > most {
		value = -value
	}
	value *= 1 / float32(most)
	index := int(r.Bits(8))
	if index >= len(steps) {
		return
	}
	for i := range e.low.samples {
		code := r.Bits(codeSize)
		sign := uint32(1) << (codeSize - 1)
		part := steps[index]
		change := float32(part * (1 / float32(sign)))
		for bit := sign >> 1; bit > 0; bit >>= 1 {
			if code&bit != 0 {
				change += part
			}
			part *= 0.5
		}
		if code&sign != 0 {
			value = max(value-change, -3)
		} else {
			value = min(value+change, 3)
		}
		index = min(max(index+int(changes[code&(sign-1)]), 0), len(steps)-1)
		e.low.samples[i] = value * e.low.scale
	}
}

// symbol reads a code. A rare value has a special code before it.
//
// Parameters:
//   - book: the codebook.
func (e *express) symbol(book *bitio.VLC) int {
	if v := e.bits.VLC(book); v >= 0 {
		return int(v)
	}
	return int(e.bits.Bits(int(e.bits.Bits(3)) + 1))
}

// enough tells if the chunk has sufficient bits. If not, the function moves to the end of the chunk.
//
// Parameters:
//   - n: the number of bits.
func (e *express) enough(n int) bool {
	left := e.bits.Left()
	if left >= n {
		return true
	}
	e.bits.Skip(max(left, 0))
	return false
}

// parseTones reads the scale factors of the tones and the tones of all groups.
//
// Parameters:
//   - id: the type of the chunk.
//   - data: the chunk.
func (e *express) parseTones(id int, data []byte) {
	if len(data) == 0 {
		return
	}
	e.bits = bitio.NewLittleReader(data)
	if id != chunkTones {
		if len(data)*8 < 6*len(e.toneScales) {
			return
		}
		for i := range e.toneScales {
			e.toneScales[i] = uint8(e.bits.Bits(6))
		}
	}
	if id != chunkScales {
		for group := range toneGroups {
			if !e.parseToneGroup(group) {
				return
			}
		}
	}
}

// parseToneGroup reads the tones of a group. The tones of the last group are the shortest ones. The result is false after an
// error.
//
// Parameters:
//   - group: the number of the group. It has 1<<group subframes.
func (e *express) parseToneGroup(group int) bool {
	r, book := &e.bits, littleBooks().toneGroups[group]
	for i := 0; i < 1<<group; {
		limits := &e.toneRanges[group][(e.number<<group+i)&31]
		limits[0] = e.nextTone
		distance := 0
		for frequency := 1; ; frequency++ {
			if r.Left() < 1 {
				return false
			}
			code := e.symbol(book)
			if code >= len(toneAmplitudes) {
				return false
			}
			if distance = int(r.Bits(code>>2)) + int(toneAmplitudes[code]); distance <= 1 {
				break
			}
			if frequency += distance - 2; frequency>>(5-group) > e.subbands*4-6 {
				return false
			}
			e.parseTone(group, frequency)
		}
		limits[1] = e.nextTone
		if i++; distance != 0 {
			i += 7 // The next subframes have no tones.
		}
	}
	return true
}

// parseTone reads the amplitudes and the phases of a tone.
//
// Parameters:
//   - group: the group.
//   - frequency: the frequency of the tone.
func (e *express) parseTone(group, frequency int) {
	r, b := &e.bits, littleBooks()
	var levels, phases [allExpressChannels]int
	first := int(r.Bits(bits.Len(uint(e.total - 1))))
	level := e.symbol(b.toneScale) + int(e.toneScales[subbandForFrequency[frequency>>(7-group)]]) + e.narrowSize - 2
	if level < 0 || level >= silent {
		level = 0
	}
	levels[first], phases[first] = level, int(r.Bits(3))
	for i := range e.total {
		if i != first && r.Flag() {
			levels[i] = level - e.symbol(b.damping)
			phases[i] = phases[first] - e.symbol(b.phase)
		}
	}
	if level == 0 {
		return
	}
	t := &e.tones[e.nextTone]
	e.nextTone = (e.nextTone + 1) % toneCount
	t.line = uint8(frequency >> (5 - group))
	t.offset = uint8(frequency & (1<<(5-group) - 1) << group)
	t.step = -(t.line&1)<<7 - t.offset*4
	shift := int(phaseShifts[t.line&3*2+uint8(frequency&1)]) - (int(t.step)<<(5-group) - int(t.step))
	for i := range e.count {
		t.amplitudes[i] = uint8(max(levels[i], 0))
		t.phases[i] = uint8(128 - phases[i]*32 + shift)
	}
}
