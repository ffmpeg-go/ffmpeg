// Stream format of spectral band replication in AAC
// Copyright (c) 2008-2009 Robert Swain ( rob opendot cl )
// Copyright (c) 2009-2010 Alex Converse <alex.converse@gmail.com>
// Copyright (c) 2013 MIPS Technologies, Inc., California.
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

// Ported to Go from libavcodec/aacsbr_template.c in FFmpeg 9.1.

package aac

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are limits of the format. The largest values are for USAC.
const (
	maxEnvelopes     = 8
	maxReplicated    = 48 // The largest number of bands that the replication makes.
	maxNoiseBands    = 5
	largestLevel     = 127
	largestNoise     = 30
	extensionStereo  = 2 // The number of the extension for parametric stereo.
	usualSlots       = 16
	shortFrameSlots  = 15 // For frames with 960 samples.
	envelopeOffset   = 2  // The number of samples that the high bands are late.
	generationOffset = 8  // The number of samples of the last frame that the replication uses again.
)

// frameClass tells which borders of the envelopes of a frame are variable.
type frameClass uint8

const (
	bothFixed frameClass = iota
	endVariable
	startVariable
	bothVariable
)

// envelopes contains the data in the stream for one channel. An envelope is a part of a frame, and it has one level for
// each group of bands. The times are in units of two samples of the filter bank.
//
// The rows of the arrays for the envelopes and for the noise start with the last row of the last frame.
type envelopes struct {
	class         frameClass
	count         int                     // The number of envelopes.
	times         [maxEnvelopes + 1]int   // The borders of the envelopes.
	lastEnd       int                     // The end of the last envelope of the last frame.
	resolutions   [maxEnvelopes + 1]uint8 // The index of the band limits for each envelope.
	isCoarse      bool                    // The levels have steps of 3 dB, and not of 1.5 dB.
	noiseCount    int                     // The number of parts with different noise.
	noiseTimes    [3]int
	attacks       [2]int // The numbers of the envelopes with a sudden sound. The first one is from the last frame.
	isTimeCoded   [maxEnvelopes]bool
	isNoiseInTime [2]bool
	filterModes   [2][maxNoiseBands]uint8 // The strength of the inverse filter, for this frame and for the last one.
	hasSines      bool
	sines         [maxReplicated]bool // The groups of bands that have a sine.
	levels        [maxEnvelopes + 1][maxReplicated]uint8
	noiseLevels   [3][maxNoiseBands]uint8
	noiseIndex    int // The position in the table with noise.
	sineIndex     int // The phase of the sines.
	hasShape      [maxEnvelopes]bool
	shapes        [maxEnvelopes]uint8
}

// replicationHeader contains the parameters that do not change in most frames.
type replicationHeader struct {
	spectrum      spectrumParameters
	limiterMode   int  // Refer to bandLimits.makeLimiter.
	limiterGain   int  // The number of the largest gain.
	hasFineGains  bool // Each band has its own gain. If it is false, a group of bands has one gain.
	hasSharpGains bool // The gains can change suddenly.
}

// readOptions reads the parameters after the range of the bands. If the stream does not contain them, they have their usual
// values.
//
// Parameters:
//   - r: the stream.
func (h *replicationHeader) readOptions(r *bitio.Reader) {
	hasBands, hasGains := r.Flag(), r.Flag()
	p := &h.spectrum
	p.bandsPerPart, p.isAltered, p.noiseBands = 2, true, 2
	if hasBands {
		p.bandsPerPart, p.isAltered, p.noiseBands = int(r.Bits(2)), r.Flag(), int(r.Bits(2))
	}
	h.limiterMode, h.limiterGain, h.hasFineGains, h.hasSharpGains = 2, 2, true, true
	if hasGains {
		h.limiterMode, h.limiterGain, h.hasFineGains, h.hasSharpGains = int(r.Bits(2)), int(r.Bits(2)), r.Flag(), r.Flag()
	}
}

// replicationStream reads the data for spectral band replication of one element.
type replicationStream struct {
	math bandMath

	rate      int         // The output sample rate.
	kind      elementType // The type of the element that had the last data.
	isStarted bool        // The decoder has all parameters. If it is false, the high bands are empty.
	hasData   bool        // The decoder has new data.
	isReset   bool        // The bands are different from those of the last frame.
	isSaved   bool        // The first entries of bands.start and bands.count are from the last frame.

	replicationHeader
	bands     bandLimits
	isCoarse  bool
	isCoupled bool // The second channel contains the balance of the two channels.
	isUSAC    bool
	hasShapes bool // The envelopes contain shapes for USAC.
	channels  [2]envelopes
	stereo    stereoStream
}

// errReplication shows that the data for the spectral band replication is not correct.
var errReplication = fmt.Errorf("invalid data for the spectral band replication: %w", avutil.ErrInvalidData)

// turnOff stops the replication. The decoder then only doubles the sample rate.
func (s *replicationStream) turnOff() {
	s.isStarted, s.isUSAC, s.hasData = false, false, false
	s.bands.start[1], s.bands.count[1] = replicationBands/2, 0
	for i := range s.channels {
		s.channels[i].attacks[1] = -1
	}
	s.spectrum = noSpectrum
}

// keepRange keeps the range of the replicated bands of the last frame.
func (s *replicationStream) keepRange() {
	s.bands.start[0], s.bands.count[0] = s.bands.start[1], s.bands.count[1]
}

// readExtension reads the data for one frame from a fill element. If the data is not correct, the replication stops until the
// next parameters.
//
// Parameters:
//   - r: the stream. The function starts after the type of the extension.
//   - size: the number of bytes in the fill element.
//   - kind: the type of the element before the fill element.
//   - slots: the number of time slots in a frame.
//   - hasChecksum: true if the data starts with a checksum.
//   - rate: the output sample rate.
//   - hasStereo: true if the stream can have parameters for parametric stereo.
//
// The result is true if the data contains parameters for parametric stereo.
func (s *replicationStream) readExtension(r bitio.Reader, size int, kind elementType, slots int, hasChecksum bool, rate int,
	hasStereo bool,
) (isStereo bool) {
	start := limitedPosition(&r)
	s.isReset = false
	if s.rate == 0 {
		s.rate = rate
	}
	if hasChecksum {
		r.Skip(10)
	}
	s.keepRange()
	s.isSaved = true
	if r.Flag() {
		s.readHeader(&r, false)
	}
	if s.isReset {
		s.resetBands()
	}
	if s.isStarted {
		s.kind, s.hasData = kind, true
		if s.readChannels(&r, kind, slots) != nil {
			s.turnOff()
		} else {
			isStereo = s.readExtensions(&r, hasStereo)
		}
	}
	if used := (limitedPosition(&r) - start + 4 + 7) / 8; used > size {
		s.turnOff()
	}
	return isStereo
}

// readHeader reads the parameters that do not change in most frames.
//
// Parameters:
//   - r: the stream.
//   - isUSAC: true for the format of USAC, in which a part of the parameters is at a different position.
func (s *replicationStream) readHeader(r *bitio.Reader, isUSAC bool) {
	s.isStarted, s.hasData, s.isUSAC = true, false, isUSAC
	last, p := s.replicationHeader, &s.spectrum
	if !isUSAC {
		s.isCoarse = r.Flag()
	}
	p.start, p.stop = int(r.Bits(4)), int(r.Bits(4))
	if !isUSAC {
		p.crossover = int(r.Bits(3))
	}
	r.Skip(2)
	s.readOptions(r)
	s.compareHeader(&last)
}

// compareHeader finds the effects of new parameters.
//
// Parameters:
//   - last: the parameters before the change.
func (s *replicationStream) compareHeader(last *replicationHeader) {
	if s.spectrum != last.spectrum {
		s.isReset = true
	}
	if s.limiterMode != last.limiterMode && !s.isReset {
		s.bands.makeLimiter(s.math, s.limiterMode)
	}
}

// readUSAC reads the data for one frame of USAC. After an error, the replication stops until the next parameters.
//
// Parameters:
//   - r: the stream.
//   - usual: the parameters in the configuration. A frame can select them.
//   - isPair: true for two channels.
//   - isIndependent: true if the frame does not use the data of the last frame.
//   - rate: the output sample rate.
func (s *replicationStream) readUSAC(r *bitio.Reader, usual *replicationHeader, isPair, isIndependent bool, rate int) error {
	s.isReset, s.isUSAC, s.rate, s.kind = false, true, rate, singleElement
	if isPair {
		s.kind = pairElement
	}
	hasOptions := isIndependent || r.Flag()
	hasHeader := isIndependent || hasOptions && r.Flag()
	if hasOptions {
		s.isCoarse, s.spectrum.crossover = r.Flag(), int(r.Bits(4))
		r.Skip(1) // The method to make the high bands smoother.
	}
	if hasHeader {
		if r.Flag() {
			last := s.replicationHeader
			s.replicationHeader = *usual
			s.spectrum.crossover = last.spectrum.crossover
			s.compareHeader(&last)
		} else {
			s.readHeader(r, true)
		}
		s.isStarted = true
	}
	s.keepRange()
	s.isSaved = true
	if s.isReset {
		s.resetBands()
	}
	s.hasData = true
	read := s.readSingle
	if isPair {
		read = s.readPair
	}
	err := read(r, usualSlots, isIndependent)
	if err != nil {
		s.turnOff()
	}
	return err
}

// resetBands calculates the limits of the bands. If this is not possible, it stops the replication.
func (s *replicationStream) resetBands() {
	if s.bands.find(s.math, &s.spectrum, s.rate, s.limiterMode) != nil {
		s.turnOff()
		return
	}
	for i := range s.channels {
		s.channels[i].noiseIndex = 0
	}
}

// readChannels reads the data for the channels of an element.
//
// Parameters:
//   - r: the stream.
//   - kind: the type of the element.
//   - slots: the number of time slots in a frame.
func (s *replicationStream) readChannels(r *bitio.Reader, kind elementType, slots int) error {
	switch kind {
	case singleElement, couplingElement:
		if r.Flag() {
			r.Skip(4)
		}
		return s.readSingle(r, slots, false)
	case pairElement:
		if r.Flag() {
			r.Skip(8)
		}
		return s.readPair(r, slots, false)
	}
	return errReplication
}

// readSingle reads the data for one channel.
//
// Parameters:
//   - r: the stream.
//   - slots: the number of time slots in a frame.
//   - isIndependent: refer to readCoding.
func (s *replicationStream) readSingle(r *bitio.Reader, slots int, isIndependent bool) error {
	e := &s.channels[0]
	if err := s.readTimes(r, e, slots); err != nil {
		return err
	}
	s.readCoding(r, e, isIndependent)
	s.readFilterModes(r, e)
	if err := s.readLevels(r, 0); err != nil {
		return err
	}
	if err := s.readNoise(r, 0); err != nil {
		return err
	}
	s.readSines(r, e)
	return nil
}

// readPair reads the data for two channels.
//
// Parameters: refer to readSingle.
func (s *replicationStream) readPair(r *bitio.Reader, slots int, isIndependent bool) error {
	first, second := &s.channels[0], &s.channels[1]
	s.isCoupled = r.Flag()
	if err := s.readTimes(r, first, slots); err != nil {
		return err
	}
	if s.isCoupled {
		second.copyTimes(first)
	} else if err := s.readTimes(r, second, slots); err != nil {
		return err
	}
	s.readCoding(r, first, isIndependent)
	s.readCoding(r, second, isIndependent)
	s.readFilterModes(r, first)
	if s.isCoupled {
		second.filterModes[1] = second.filterModes[0]
		second.filterModes[0] = first.filterModes[0]
	} else {
		s.readFilterModes(r, second)
	}

	// The levels and the noise of a channel are together if the channels are coupled.
	steps := [4]func(*bitio.Reader, int) error{s.readLevels, s.readLevels, s.readNoise, s.readNoise}
	if s.isCoupled {
		steps[1], steps[2] = steps[2], steps[1]
	}
	for i, step := range steps {
		channel := i & 1
		if s.isCoupled {
			channel = i >> 1
		}
		if err := step(r, channel); err != nil {
			return err
		}
	}
	s.readSines(r, first)
	s.readSines(r, second)
	return nil
}

// borderBits contains the size of the number of an envelope for each number of envelopes.
var borderBits = [6]int{0, 1, 2, 2, 3, 3}

// readTimes reads the borders of the envelopes.
//
// Parameters:
//   - r: the stream.
//   - e: the data of the channel.
//   - slots: the number of time slots in a frame.
func (s *replicationStream) readTimes(r *bitio.Reader, e *envelopes, slots int) error {
	lastCount := e.count
	e.resolutions[0] = e.resolutions[e.count]
	e.isCoarse = s.isCoarse
	e.lastEnd = e.times[e.count]

	class, pointer := frameClass(r.Bits(2)), 0
	if class == bothFixed {
		count := 1 << r.Bits(2)
		if count > 4 && !s.isUSAC {
			return errReplication
		}
		e.count = count
		if count == 1 {
			e.isCoarse = false
		}
		width := (slots + count/2) / count
		for i := range count {
			e.times[i] = i * width
		}
		e.times[count] = slots
		resolution := uint8(r.Bit())
		for i := range count {
			e.resolutions[i+1] = resolution
		}
	} else {
		start, end, before, after := 0, slots, 0, 0 // The numbers of borders that depend on the start and on the end.
		if class != endVariable {
			start = int(r.Bits(2))
		}
		if class != startVariable {
			end += int(r.Bits(2))
		}
		if class != endVariable {
			before = int(r.Bits(2))
		}
		if class != startVariable {
			after = int(r.Bits(2))
		}
		count := before + after + 1
		if count > 5 {
			e.times[0] = start // FFmpeg also keeps this value after the error.
			return errReplication
		}
		e.count = count
		e.times[0], e.times[count] = start, end
		for i := range before {
			e.times[i+1] = e.times[i] + 2*int(r.Bits(2)) + 2
		}
		for i := range after {
			e.times[count-1-i] = e.times[count-i] - 2*int(r.Bits(2)) - 2
		}
		pointer = int(r.Bits(borderBits[count]))
		for i := range count {
			if class == endVariable {
				e.resolutions[count-i] = uint8(r.Bit())
			} else {
				e.resolutions[i+1] = uint8(r.Bit())
			}
		}
	}
	e.class = class
	if pointer > e.count+1 {
		return errReplication
	}
	for i := range e.count {
		if e.times[i] >= e.times[i+1] {
			return errReplication
		}
	}

	e.noiseCount = min(e.count, 2)
	e.noiseTimes[0], e.noiseTimes[e.noiseCount] = e.times[0], e.times[e.count]
	hasEndPointer := class == endVariable || class == bothVariable
	if e.noiseCount > 1 {
		border := 0
		switch {
		case class == bothFixed:
			border = e.count / 2
		case hasEndPointer:
			border = e.count - max(pointer-1, 1)
		case pointer == 0:
			border = 1
		case pointer == 1:
			border = e.count - 1
		default:
			border = pointer - 1
		}
		e.noiseTimes[1] = e.times[border]
	}

	e.moveAttack(lastCount)
	switch {
	case hasEndPointer && pointer > 0:
		e.attacks[1] = e.count + 1 - pointer
	case class == startVariable && pointer > 1:
		e.attacks[1] = pointer - 1
	}
	return nil
}

// moveAttack keeps the attack of the last frame if it is at the border to the present frame.
//
// Parameters:
//   - lastCount: the number of envelopes in the last frame.
func (e *envelopes) moveAttack(lastCount int) {
	if e.attacks[1] == lastCount {
		e.attacks[0] = 0
	} else {
		e.attacks[0] = -1
	}
	e.attacks[1] = -1
}

// copyTimes copies the borders of the envelopes from the other channel.
//
// Parameters:
//   - from: the data of the other channel.
func (e *envelopes) copyTimes(from *envelopes) {
	e.resolutions[0] = e.resolutions[e.count]
	e.lastEnd = e.times[e.count]
	e.moveAttack(e.count)
	copy(e.resolutions[1:], from.resolutions[1:])
	e.class, e.count, e.times, e.isCoarse = from.class, from.count, from.times, from.isCoarse
	e.noiseCount, e.noiseTimes, e.attacks[1] = from.noiseCount, from.noiseTimes, from.attacks[1]
}

// readCoding reads how the stream contains the levels.
//
// Parameters:
//   - r: the stream.
//   - e: the data of the channel.
//   - isIndependent: true if the first level cannot use the last frame. Only USAC has these frames.
func (s *replicationStream) readCoding(r *bitio.Reader, e *envelopes, isIndependent bool) {
	isIndependent = isIndependent && s.isUSAC // The function turnOff can clear isUSAC before this function.
	for _, list := range [2][]bool{e.isTimeCoded[:e.count], e.isNoiseInTime[:e.noiseCount]} {
		for i := range list {
			list[i] = (i > 0 || !isIndependent) && r.Flag()
		}
	}
}

// readFilterModes reads the strength of the inverse filter for each noise band.
//
// Parameters:
//   - r: the stream.
//   - e: the data of the channel.
func (s *replicationStream) readFilterModes(r *bitio.Reader, e *envelopes) {
	e.filterModes[1] = e.filterModes[0]
	for i := range s.bands.noiseCount {
		e.filterModes[0][i] = uint8(r.Bits(2))
	}
}

// readSines reads the groups of bands that have a sine.
//
// Parameters:
//   - r: the stream.
//   - e: the data of the channel.
func (s *replicationStream) readSines(r *bitio.Reader, e *envelopes) {
	if e.hasSines = r.Flag(); e.hasSines {
		for i := range s.bands.counts[1] {
			e.sines[i] = r.Flag()
		}
	}
}

// readLevels reads the levels of the envelopes.
//
// Parameters:
//   - r: the stream.
//   - channel: the number of the channel.
func (s *replicationStream) readLevels(r *bitio.Reader, channel int) error {
	e := &s.channels[channel]
	book, size, step := timeFine, 7, 1
	if channel == 1 && s.isCoupled {
		book, size, step = timeBalanceFine, 6, 2
	}
	if e.isCoarse {
		book += timeCoarse
		size--
	}
	overTime, overBands := replicationBooks[book], replicationBooks[book+1]
	isOdd := s.bands.counts[1] & 1
	for i := range e.count {
		last, levels, first := &e.levels[i], &e.levels[i+1], 0
		if !e.isTimeCoded[i] {
			// USAC has this level also after an error, when there are no bands.
			levels[0], first = uint8(step*int(r.Bits(size))), 1
		}
		for j := first; j < s.bands.counts[e.resolutions[i+1]]; j++ {
			var level int
			switch from, to := e.resolutions[i], e.resolutions[i+1]; {
			case !e.isTimeCoded[i]:
				level = int(levels[j-1]) + step*int(r.VLC(overBands))
			case from == to:
				level = int(last[j]) + step*int(r.VLC(overTime))
			case to == 1:
				level = int(last[(j+isOdd)/2]) + step*int(r.VLC(overTime))
			default:
				level = int(last[max(2*j-isOdd, 0)]) + step*int(r.VLC(overTime))
			}
			// The value stays in the memory after an error, because a later frame can use it.
			if levels[j] = uint8(level); levels[j] > largestLevel {
				return errReplication
			}
		}
		if s.isUSAC && s.hasShapes {
			if e.hasShape[i] = r.Flag(); e.hasShape[i] {
				e.shapes[i] = uint8(r.Bits(2))
			}
		}
	}
	e.levels[0] = e.levels[e.count]
	return nil
}

// readNoise reads the levels of the noise.
//
// Parameters: refer to readLevels.
func (s *replicationStream) readNoise(r *bitio.Reader, channel int) error {
	e := &s.channels[channel]
	overTime, overBands, step := replicationBooks[noiseTime], replicationBooks[bandCoarse], 1
	if channel == 1 && s.isCoupled {
		overTime, overBands, step = replicationBooks[noiseTimeBalance], replicationBooks[bandBalanceCoarse], 2
	}
	for i := range e.noiseCount {
		last, levels, first := &e.noiseLevels[i], &e.noiseLevels[i+1], 0
		if !e.isNoiseInTime[i] {
			levels[0], first = uint8(step*int(r.Bits(5))), 1
		}
		for j := first; j < s.bands.noiseCount; j++ {
			var level int
			if e.isNoiseInTime[i] {
				level = int(last[j]) + step*int(r.VLC(overTime))
			} else {
				level = int(levels[j-1]) + step*int(r.VLC(overBands))
			}
			if levels[j] = uint8(level); levels[j] > largestNoise {
				return errReplication
			}
		}
	}
	e.noiseLevels[0] = e.noiseLevels[e.noiseCount]
	return nil
}

// readExtensions reads the extensions after the data of the channels.
//
// Parameters:
//   - r: the stream.
//   - hasStereo: refer to readExtension.
//
// The result is true if the data contains parameters for parametric stereo.
func (s *replicationStream) readExtensions(r *bitio.Reader, hasStereo bool) (isStereo bool) {
	if !r.Flag() {
		return false
	}
	left := int(r.Bits(4))
	if left == 15 {
		left += int(r.Bits(8))
	}
	for left *= 8; left > 7; {
		left -= 2
		if r.Bits(2) != extensionStereo || !hasStereo {
			break
		}
		left -= s.stereo.read(r, left)
		isStereo = true
	}
	if left > 0 {
		r.Skip(left)
	}
	return isStereo
}
