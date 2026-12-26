// MLP decoder
// Copyright (c) 2007-2008 Ian Caulfield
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

// Ported to Go from libavcodec/mlpdec.c in FFmpeg 9.1.

package mlp

import (
	"fmt"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the parts of the parameters that a substream can change. Each one is a bit in the field present.
const (
	partPresence = 1 << (7 - iota)
	partBlockSize
	partMatrices
	partOutputShifts
	partSteps
	partForward
	partFeedback
	partOffset
)

// largestLowBits is the largest number of bits of a residual with a variable-length code.
const largestLowBits = 24

// errLength is the error for a substream that does not end at the correct position.
var errLength = fmt.Errorf("incorrect length of an MLP substream: %w", avutil.ErrInvalidData)

// channel has the parameters to read and predict the samples of a channel.
type channel struct {
	filter     predictionFilter
	offset     int32 // The value to add to each residual, from the stream.
	fullOffset int32 // This is offset and the values for the type of the code.
	codebook   int   // The table for the variable-length codes, or zero if there are only low bits.
	bits       int   // The number of bits after the code, which includes step.
	step       int   // The number of low bits that are always zero.
}

// mask returns the bits of a sample that are not always zero.
func (c *channel) mask() int32 { return -1 << c.step }

// updateOffset calculates fullOffset.
func (c *channel) updateOffset() {
	low := c.bits - c.step
	shift := low - 1
	c.fullOffset = c.offset
	if c.codebook > 0 {
		shift = low + 2 - c.codebook
		c.fullOffset -= 7 << low
	}
	if shift >= 0 {
		c.fullOffset -= 1 << shift
	}
}

// substream is a part of the stream that has some of the channels. With the substreams before it, it is a complete program.
type substream struct {
	isStarted    bool   // The decoder has the first parameters.
	isEnd        bool   // The stream ends after this access unit.
	mask         uint64 // The channel layout.
	encoding     avutil.MatrixEncoding
	lastEncoding avutil.MatrixEncoding // The value in the last frame.

	hasNoiseTable     bool // The noise comes from a table, not from two more channels.
	noiseShift        int
	seed              uint32 // The state of the noise.
	hasSizes          bool   // Each block has a size.
	first, last       int    // The channels in the substream.
	coded             uint32 // One bit for each channel in the substream.
	lastMatrixChannel int
	assignment        [maxChannels]uint8 // The channel for each position in the output.
	outputShifts      [maxChannels]uint8

	present     uint32
	blockSize   int
	position    int // The number of samples in this access unit.
	matrices    [maxMatrices]matrix
	matrixCount int
	channels    [maxChannels]channel

	matrixChanges int // The number of changes in this access unit.
	filterChanges [maxChannels][2]int
}

// decode reads the residual of all blocks in an access unit and applies the filters. Incorrect parameters only stop this substream.
//
// Parameters:
//   - d: the decoder.
//   - index: the index of the substream.
//   - data: the data of the substream.
func (s *substream) decode(d *decoder, index int, data []byte) error {
	r := bitio.NewReader(data)
	s.position, s.matrixChanges, s.filterChanges = 0, 0, [maxChannels][2]int{}
	for isLast := false; !isLast; isLast = r.Flag() {
		if r.Flag() {
			if r.Flag() {
				if !s.start(d, index, &r) {
					return nil
				}
				s.isStarted = true
			}
			if !s.isStarted || !s.readParameters(d, &r) {
				return nil
			}
		}
		if !s.isStarted || s.isRepeated(d, index) {
			return nil
		}
		if err := s.readBlock(d, &r); err != nil {
			return err
		}
		if r.Left() <= 0 {
			return errLength
		}
	}
	r.Skip(-r.Position() & 15)

	const endMarker = 0xD234
	if r.Left() >= 32 {
		if r.Bits(16) != endMarker {
			return errLength
		}
		value := int(r.Bits(16))
		if d.isTrueHD && value&0x2000 != 0 {
			s.position -= min(value&0x1FFF, s.position)
		} else if !d.isTrueHD && value != endMarker {
			return errLength
		}
		s.isEnd = true
	}
	if d.hasChecks[index] {
		if r.Left() != 16 {
			return errLength
		}
		r.Skip(16)
	}
	if r.Left() != 0 {
		return errLength
	}
	return nil
}

// isRepeated tells if a different substream has the same channels, and the decoder must use that one.
//
// Parameters:
//   - d: the decoder.
//   - index: the index of the substream.
func (s *substream) isRepeated(d *decoder, index int) bool {
	if index == d.last {
		return false
	}
	if index > 0 && s.first <= d.substreams[index-1].last {
		switch d.Channels() {
		case 6:
			if d.substreamInfo>>2&3 != 3 {
				return true
			}
		case 8:
			if info := d.substreamInfo >> 4 & 7; info != 7 && info != 6 && info != 3 {
				return true
			}
		}
	}
	return s.coded&d.substreams[d.last].coded != 0
}

// start reads the header that sets all parameters to their first values. The result is false if the header is incorrect.
//
// Parameters:
//   - d: the decoder.
//   - index: the index of the substream.
//   - r: the data of the substream.
func (s *substream) start(d *decoder, index int, r *bitio.Reader) bool {
	const marker = 0x31ea
	if r.Bits(13) != marker>>1 {
		return false
	}
	hasNoiseTable := r.Flag()
	r.Skip(16)
	first, last, lastMatrix := int(r.Bits(4)), int(r.Bits(4)), int(r.Bits(4))
	switch {
	case hasNoiseTable && !d.isTrueHD,
		lastMatrix >= maxChannels,
		lastMatrix >= mostMLPChannels && !hasNoiseTable,
		last >= maxChannels, last+1 < first:
		return false
	}
	s.first, s.last, s.lastMatrixChannel, s.hasNoiseTable = first, last, lastMatrix, hasNoiseTable
	s.coded = 1<<(last+1) - 1<<first
	if d.downmix != 0 && d.downmix&^s.mask == 0 && d.last > index {
		d.last = index
	}
	s.noiseShift, s.seed = int(r.Bits(4)), r.Bits(23)
	r.Skip(19)
	s.hasSizes = r.Flag()
	r.Skip(8 + 16)
	if !s.readAssignment(d.isTrueHD, r) {
		return false
	}
	r.Skip(8)

	s.present, s.matrixCount, s.blockSize = 0xff, 0, 8
	s.outputShifts = [maxChannels]uint8{}
	for i := range s.channels {
		s.channels[i].step = 0
	}
	for i := s.first; i <= s.last; i++ {
		c := &s.channels[i]
		c.filter.forward.order, c.filter.feedback.order = 0, 0
		c.filter.forward.shift, c.filter.feedback.shift = 0, 0
		c.offset, c.fullOffset, c.codebook, c.bits = 0, -1<<23, 0, 24
	}
	if index == d.last {
		d.Stream.Layout = avutil.LayoutFromMask(s.mask)
		if d.reorder {
			s.reorder()
		}
	}
	return true
}

// readAssignment reads the position in the output for each channel. The result is false if there is an incorrect position.
//
// Parameters:
//   - isTrueHD: the positions are for a TrueHD stream.
//   - r: the data of the substream.
func (s *substream) readAssignment(isTrueHD bool, r *bitio.Reader) bool {
	s.assignment = [maxChannels]uint8{}
	for ch := range s.lastMatrixChannel + 1 {
		position := int(r.Bits(6))
		if isTrueHD {
			position = trueHDChannel(s.mask, position)
		}
		if position < 0 || position > s.lastMatrixChannel {
			return false
		}
		s.assignment[position] = uint8(ch)
	}
	return true
}

// reorder changes the assignment for the layouts of an MLP stream that have the front center channel after the other ones.
func (s *substream) reorder() {
	a := &s.assignment
	switch s.mask {
	case maskQuad | maskLowFrequency, mask5Back:
		a[2], a[3], a[4] = a[4], a[2], a[3]
	case mask5Point1Back:
		a[2], a[3], a[4], a[5] = a[4], a[5], a[2], a[3]
	}
}

// readParameters reads the parameters that can change in each block. The result is false if they are incorrect.
//
// Parameters:
//   - d: the decoder.
//   - r: the data of the substream.
func (s *substream) readParameters(d *decoder, r *bitio.Reader) bool {
	// has tells if a part can be in the stream, and is there.
	has := func(part uint32) bool { return s.present&part != 0 && r.Flag() }
	if has(partPresence) {
		s.present = r.Bits(8)
	}
	if has(partBlockSize) {
		if s.blockSize = int(r.Bits(9)); s.blockSize < 8 || s.blockSize > d.unitSize {
			s.blockSize = 0
			return false
		}
	}
	if has(partMatrices) && !s.readMatrices(d.isTrueHD, r) {
		return false
	}
	if has(partOutputShifts) {
		for i := range s.lastMatrixChannel + 1 {
			s.outputShifts[i] = uint8(max(r.Signed(4), 0))
		}
	}
	var changed uint32
	if has(partSteps) {
		for i := range s.last + 1 {
			s.channels[i].step = int(r.Bits(4))
			changed |= 1 << i
		}
	}
	isCorrect := true
	for i := s.first; i <= s.last && isCorrect; i++ {
		if r.Flag() {
			changed |= 1 << i
			isCorrect = s.readChannel(i, r)
		}
	}
	for ; changed != 0; changed &= changed - 1 {
		c := &s.channels[bits.TrailingZeros32(changed)]
		if c.codebook > 0 && c.bits < c.step {
			c.step, isCorrect = 0, false
		}
		c.updateOffset()
	}
	return isCorrect
}

// readMatrices reads the matrices. The result is false if they are incorrect.
//
// Parameters:
//   - isTrueHD: the stream can have more matrices than an MLP stream.
//   - r: the data of the substream.
func (s *substream) readMatrices(isTrueHD bool, r *bitio.Reader) bool {
	const fraction = 14 // The number of fractional bits of a factor.
	s.matrixChanges++
	if s.matrixChanges > 2 {
		return false
	}
	count, most := int(r.Bits(4)), mostMLPMatrices
	if isTrueHD {
		most = maxMatrices
	}
	s.matrixCount = 0
	if count > most {
		return false
	}
	channels := s.lastMatrixChannel + 1
	if !s.hasNoiseTable {
		channels += noiseChannels
	}
	for i := range count {
		m := &s.matrices[i]
		*m = matrix{output: int(r.Bits(4))}
		size := int(r.Bits(4))
		m.hasLowBits = r.Flag()
		if m.output > s.lastMatrixChannel || size > fraction {
			return false
		}
		for ch := range channels {
			if r.Flag() {
				m.factors[ch] = r.Signed(size+2) << (fraction - size)
			}
		}
		if s.hasNoiseTable {
			m.noiseShift = int(r.Bits(4))
		}
	}
	s.matrixCount = count
	return true
}

// readChannel reads the parameters of a channel. The result is false if they are incorrect.
//
// Parameters:
//   - index: the index of the channel.
//   - r: the data of the substream.
func (s *substream) readChannel(index int, r *bitio.Reader) bool {
	c := &s.channels[index]
	forward, feedback := &c.filter.forward, &c.filter.feedback
	if s.present&partForward != 0 && r.Flag() {
		s.filterChanges[index][0]++
		if s.filterChanges[index][0] > 2 || !forward.read(r, maxForward, false) {
			return false
		}
	}
	if s.present&partFeedback != 0 && r.Flag() {
		s.filterChanges[index][1]++
		if s.filterChanges[index][1] > 2 || !feedback.read(r, maxFeedback, true) {
			return false
		}
	}
	if forward.order+feedback.order > maxForward || forward.order > 0 && feedback.order > 0 && forward.shift != feedback.shift {
		return false
	}
	if forward.order == 0 && feedback.order > 0 {
		forward.shift = feedback.shift
	}
	if s.present&partOffset != 0 && r.Flag() {
		c.offset = r.Signed(15)
	}
	c.codebook, c.bits = int(r.Bits(2)), int(r.Bits(5))
	if c.codebook > 0 && c.bits > largestLowBits {
		c.bits = 0
		return false
	}
	return true
}

// read reads one part of a filter. The result is false if it is incorrect.
//
// Parameters:
//   - r: the data of the substream.
//   - most: the largest order.
//   - canHaveHistory: the stream can contain the last values.
func (f *filterPart) read(r *bitio.Reader, most int, canHaveHistory bool) bool {
	const mostBits = 16
	order := int(r.Bits(4))
	if order > most {
		return false
	}
	if f.order = order; order == 0 {
		return true
	}
	f.shift = int(r.Bits(4))
	size, shift := int(r.Bits(5)), int(r.Bits(3))
	if size < 1 || size+shift > mostBits {
		return false
	}
	for i := range f.factors[:order] {
		f.factors[i] = r.Signed(size) << shift
	}
	if !r.Flag() {
		return true
	}
	if !canHaveHistory {
		return false
	}
	size, shift = int(r.Bits(4)), int(r.Bits(4))
	for i := range f.history[:order] {
		f.history[i] = r.Signed(size) << shift
	}
	return true
}

// readBlock reads the residual of a block and applies the prediction filters.
//
// Parameters:
//   - d: the decoder.
//   - r: the data of the substream.
func (s *substream) readBlock(d *decoder, r *bitio.Reader) error {
	if s.hasSizes {
		r.Skip(16)
	}
	start, end := s.position, s.position+s.blockSize
	if end > d.unitSize {
		return fmt.Errorf("too many samples in an MLP access unit: %w", avutil.ErrInvalidData)
	}
	for i := range d.lowBits {
		clear(d.lowBits[i][start:end])
	}
	for i := start; i < end; i++ {
		for j := range s.matrices[:s.matrixCount] {
			if s.matrices[j].hasLowBits {
				d.lowBits[j][i] = uint8(r.Bits(1))
			}
		}
		for ch := s.first; ch <= s.last; ch++ {
			c := &s.channels[ch]
			value := int32(0)
			if c.codebook > 0 {
				if value = r.VLC(residualCodes[c.codebook-1]); value < 0 {
					return fmt.Errorf("incorrect code in an MLP substream: %w", avutil.ErrInvalidData)
				}
			}
			if low := c.bits - c.step; low > 0 {
				value = value<<low + int32(r.Bits(low))
			}
			d.samples[ch][i] = (value + c.fullOffset) << c.step
		}
	}
	for ch := s.first; ch <= s.last; ch++ {
		c := &s.channels[ch]
		c.filter.apply(d.samples[ch][start:end], c.mask())
	}
	s.position = end
	if s.hasSizes {
		r.Skip(8)
	}
	return nil
}

// fillNoiseChannels makes the noise for two channels. The matrices use them as input.
//
// Parameters:
//   - a: the samples of the first channel.
//   - b: the samples of the second channel.
func (s *substream) fillNoiseChannels(a, b []int32) {
	seed := s.seed
	for i := range a {
		high := uint32(uint16(seed >> 7))
		a[i], b[i] = int32(int8(seed>>15))<<s.noiseShift, int32(int8(high))<<s.noiseShift
		seed = seed<<16 ^ high ^ high<<5
	}
	s.seed = seed
}

// fillNoise gets noise values from the table.
//
// Parameters:
//   - noise: the function writes the values here.
func (s *substream) fillNoise(noise []int8) {
	seed := s.seed
	for i := range noise {
		index := seed >> 15 & 0xFF
		noise[i] = noiseTable[index]
		seed = seed<<8 ^ index ^ index<<5
	}
	s.seed = seed
}
