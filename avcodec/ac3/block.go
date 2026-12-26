// Blocks of AC-3
// Copyright (c) 2006 Kartikey Mahendra BHATT (bhattkm at gmail dot com)
// Copyright (c) 2007-2008 Bartlomiej Wolowiec <bartek.wolowiec@gmail.com>
// Copyright (c) 2007 Justin Ruggles <justin.ruggles@gmail.com>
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

// Ported to Go from libavcodec/ac3dec.c in FFmpeg 9.1.

package ac3

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// syntax contains the information that applies to all channels. A block changes only a part of it.
type syntax struct {
	// These fields tell which information the blocks of the present frame have.
	hasBlockSwitch, hasDither, hasAllocation, hasFastGain, hasDeltas, hasSkip bool

	snrStrategy int // 0 if the frame has one ratio for all blocks, 1 for one ratio in each block, or 2 for each channel.

	allocation    allocation
	isFirstLeak   bool                          // The next block must have the leak of the coupling channel.
	hasCoupling   [maxBlocks]bool               // The block uses the coupling channel.
	newCoupling   [maxBlocks]bool               // The block of an E-AC-3 frame has the parameters of the coupling channel.
	strategies    [maxBlocks][maxChannels]uint8 // How each block codes the exponents. Zero repeats the last ones.
	couplingBands bandLayout
	hasPhaseFlags bool
	phaseFlags    [maxCouplingBands]bool // The band of the second channel has the opposite sign.
	rematrixCount int                    // The number of bands for which there is a flag.
	rematrixFlags [4]bool                // The channels of the band are the sum and the difference.
	extension     extension
}

// bandLayout tells how the bands of 12 frequencies are combined.
type bandLayout struct {
	joins [maxCouplingBands]bool // The band belongs to the band before it.
	count int
	sizes [maxCouplingBands]uint8 // The number of frequencies.
}

// extension contains the parameters of the spectral extension. It makes the high frequencies from a copy of lower ones.
type extension struct {
	inUse      bool
	copyStart  int // The first frequency of the copied part, which ends at start.
	start, end int
	endCode    int
	bands      bandLayout
}

// program contains the gains of one program.
type program[T coefficient] struct {
	hasHeavyRange bool
	heavyRange    T
	blockRange    T
	level         float32 // The gain for the level that the user wants.
}

// These tables convert the codes of a gain to a factor.
var (
	rangeGains = newRangeGains(5)
	heavyGains = newRangeGains(4)
)

// newRangeGains makes a table of gains.
//
// Parameters:
//   - size: the number of bits in the mantissa. The other bits are the exponent.
func newRangeGains(size int) *[256]float32 {
	t := new([256]float32)
	for i := range t {
		exponent := int(int8(i))>>size - size
		mantissa := i&(1<<size-1) | 1<<size
		t[i] = float32(math.Ldexp(float64(mantissa), exponent))
	}
	return t
}

// set gets the gains from the header of a frame.
//
// Parameters:
//   - h: the program in the header.
//   - target: the level that the user wants, or zero.
//   - isEnhanced: true for E-AC-3.
func (p *program[T]) set(h *Program, target int, isEnhanced bool) {
	if target != 0 {
		dialog := h.Dialog
		if dialog == 0 {
			dialog = -31
		}
		p.level = float32(math.Pow(2, float64(float32(target-dialog)/6)))
	}
	if !isEnhanced { // FFmpeg does not use this gain for E-AC-3.
		p.hasHeavyRange = h.HasHeavyRange
	}
	switch {
	case !h.HasHeavyRange:
	case isFixed[T]():
		p.heavyRange = T(int32(h.HeavyRange) << 1)
	default:
		p.heavyRange = T(heavyGains[h.HeavyRange])
	}
}

// readRange reads the gain of a block.
//
// Parameters:
//   - r: the source.
//   - isFirst: true for the first block of a frame.
//   - scale: the part of the gain to apply, from 0 to 6.
func (p *program[T]) readRange(r *bitio.Reader, isFirst bool, scale float32) {
	if !r.Flag() {
		if isFirst {
			p.blockRange = 1
			if isFixed[T]() {
				p.blockRange = 0
			}
		}
		return
	}
	code := r.Bits(8)
	if isFixed[T]() {
		p.blockRange = T(int32(int8(code)) & 0x1FF)
		return
	}
	gain := rangeGains[code]
	if code <= 127 || scale <= 1 { // A larger scale increases only the quiet parts.
		gain = float32(math.Pow(float64(gain), float64(scale)))
	}
	p.blockRange = T(gain)
}

// setPlainSyntax sets the information that is the same for all frames of AC-3.
func (d *decoder[T, O]) setPlainSyntax() {
	d.snrStrategy = 2
	d.hasBlockSwitch, d.hasDither, d.hasAllocation, d.hasDeltas, d.hasSkip = true, true, true, true, true
	d.hasFastGain, d.isFirstLeak = false, false
	for i := range d.channels {
		d.channels[i].isHybrid = false
	}
}

// read reads the structure of the bands.
//
// Parameters:
//   - r: the source.
//   - useDefault: true to start with the usual structure.
//   - canKeep: true if the stream has a bit that tells if there is a new structure.
//   - start, end: the limits of the bands.
//   - usual: the usual structure.
func (b *bandLayout) read(r *bitio.Reader, useDefault, canKeep bool, start, end int, usual []uint8) {
	if useDefault {
		for i, v := range usual {
			b.joins[i] = v != 0
		}
	}
	if !canKeep || r.Flag() {
		for i := start + 1; i < end; i++ {
			b.joins[i] = r.Flag()
		}
	}
	b.count, b.sizes[0] = 1, 12
	for i := start + 1; i < end; i++ {
		if b.joins[i] {
			b.sizes[b.count-1] += 12
		} else {
			b.sizes[b.count] = 12
			b.count++
		}
	}
}

// These are the stages of the bit allocation that the decoder must repeat for a channel. Refer to allocation.
const (
	keepAll = iota
	newPointers
	newMask
	newLevels
)

// stages contains the stages for each channel.
type stages [maxChannels]uint8

// raise adds stages for one channel.
//
// Parameters:
//   - channel: the index of the channel.
//   - stage: the first stage.
func (s *stages) raise(channel int, stage uint8) { s[channel] = max(s[channel], stage) }

// raiseAll calculates all stages of all channels again.
func (s *stages) raiseAll() {
	for i := range s {
		s[i] = newLevels
	}
}

// decodeBlock decodes a block to samples.
//
// Parameters:
//   - block: the index of the block.
//   - base: refer to firstBuffer.
func (d *decoder[T, O]) decodeBlock(block, base int) error {
	r, h := &d.bits, &d.header
	full := d.channels[1 : fullChannels[h.Mode]+1]
	if d.hasBlockSwitch {
		for i := range full {
			full[i].isShort = r.Flag()
		}
	}
	if d.hasDither {
		for i := range full {
			full[i].hasDither = r.Flag()
		}
	}
	for i := h.programs() - 1; i >= 0; i-- {
		d.programs[i].readRange(r, block == 0, d.rangeScale)
	}
	var s stages
	if err := d.readExtension(block); err != nil {
		return err
	}
	if err := d.readCoupling(block, &s); err != nil {
		return err
	}
	if h.Mode == ModeStereo {
		d.readRematrix(block)
	}
	if err := d.readExponents(block, &s); err != nil {
		return err
	}
	if err := d.readAllocation(block, &s); err != nil {
		return err
	}
	for i := d.firstChannel(block); i <= h.Channels; i++ {
		if err := d.channels[i].allocate(&d.allocation, s[i], i == d.lowChannel()); err != nil {
			return err
		}
	}
	if d.hasSkip && r.Flag() {
		r.Skip(8 * int(r.Bits(9)))
	}
	d.readCoefficients(block)
	if h.Mode == ModeStereo {
		d.rematrix()
	}
	d.scale()
	if d.extension.inUse {
		d.extend()
	}
	d.transform(base)
	return nil
}

// firstChannel returns the index of the first channel in a block: the coupling channel, or the channel after it.
//
// Parameters:
//   - block: the index of the block.
func (d *decoder[T, O]) firstChannel(block int) int {
	if d.hasCoupling[block] {
		return coupling
	}
	return coupling + 1
}

// readExtension reads the parameters of the spectral extension, which only E-AC-3 has.
//
// Parameters:
//   - block: the index of the block.
func (d *decoder[T, O]) readExtension(block int) error {
	r, e, isEnhanced := &d.bits, &d.extension, d.header.IsEnhanced()
	if isEnhanced && (block == 0 || r.Flag()) {
		if e.inUse = r.Flag(); e.inUse {
			if err := d.readExtensionBands(block == 0); err != nil {
				return err
			}
		}
	}
	if isEnhanced && e.inUse {
		for i := 1; i < d.lowChannel(); i++ {
			d.channels[i].readExtension(r, e)
		}
		return nil
	}
	e.inUse = false
	for i := 1; i < d.lowChannel(); i++ {
		d.channels[i].isExtended, d.channels[i].isFirstExtension = false, true
	}
	return nil
}

// readCoupling reads the parameters of the coupling channel.
//
// Parameters:
//   - block: the index of the block.
//   - s: the stages of the bit allocation. The function changes them.
func (d *decoder[T, O]) readCoupling(block int, s *stages) error {
	isNew := d.newCoupling[block]
	if !d.header.IsEnhanced() {
		if isNew = d.bits.Flag(); !isNew {
			if block == 0 {
				return fmt.Errorf("new coupling strategy must be present in block 0: %w", avutil.ErrInvalidData)
			}
			d.hasCoupling[block] = d.hasCoupling[block-1]
		}
	}
	if isNew {
		if err := d.readCouplingStrategy(block, s); err != nil {
			return err
		}
	}
	if !d.hasCoupling[block] {
		return nil
	}
	return d.readCouplingLevels(block)
}

// readCouplingStrategy reads which channels and which frequencies use the coupling channel.
//
// Parameters:
//   - block: the index of the block.
//   - s: the stages of the bit allocation. The function changes them.
func (d *decoder[T, O]) readCouplingStrategy(block int, s *stages) error {
	r, mode, isEnhanced := &d.bits, d.header.Mode, d.header.IsEnhanced()
	full := d.channels[1:d.lowChannel()]
	s.raiseAll()
	if !isEnhanced {
		d.hasCoupling[block] = r.Flag()
	}
	if !d.hasCoupling[block] {
		for i := range full {
			full[i].isCoupled, full[i].isFirstCoupling = false, true
		}
		d.isFirstLeak, d.hasPhaseFlags = isEnhanced, false
		return nil
	}
	if mode < ModeStereo {
		return fmt.Errorf("coupling not allowed in mono or dual-mono: %w", avutil.ErrInvalidData)
	}
	if isEnhanced && r.Flag() {
		return fmt.Errorf("enhanced coupling is not supported: %w", avutil.ErrUnsupported) // Also in FFmpeg.
	}
	for i := range full {
		full[i].isCoupled = isEnhanced && mode == ModeStereo || r.Flag()
	}
	if mode == ModeStereo {
		d.hasPhaseFlags = r.Flag()
	}
	start, end := int(r.Bits(4)), 0
	if d.extension.inUse {
		end = (d.extension.start - 37) / 12
	} else {
		end = int(r.Bits(4)) + 3
	}
	if start >= end {
		return fmt.Errorf("invalid coupling range (%d >= %d): %w", start, end, avutil.ErrInvalidData)
	}
	d.channels[coupling].start, d.channels[coupling].end = 12*start+37, 12*end+37
	d.couplingBands.read(r, block == 0, isEnhanced, start, end, usualCouplingBands[:])
	return nil
}

// readCouplingLevels reads the level of the coupling channel in each channel.
//
// Parameters:
//   - block: the index of the block.
func (d *decoder[T, O]) readCouplingLevels(block int) error {
	r, count, isNew := &d.bits, d.couplingBands.count, false
	for i := 1; i < d.lowChannel(); i++ {
		c := &d.channels[i]
		if !c.isCoupled {
			c.isFirstCoupling = true
			continue
		}
		if !(d.header.IsEnhanced() && c.isFirstCoupling) && !r.Flag() {
			if block == 0 {
				return fmt.Errorf("new coupling coordinates must be present in block 0: %w", avutil.ErrInvalidData)
			}
			continue
		}
		c.isFirstCoupling, isNew = false, true
		shift := 3 * r.Bits(2)
		for band := range count {
			exponent, mantissa := r.Bits(4), int32(r.Bits(4))
			if exponent == 15 {
				mantissa <<= 22
			} else {
				mantissa = (mantissa + 16) << 21
			}
			c.couplingLevels[band] = mantissa >> (exponent + shift)
		}
	}
	if d.header.Mode == ModeStereo && isNew {
		for band := range count {
			d.phaseFlags[band] = d.hasPhaseFlags && r.Flag()
		}
	}
	return nil
}

// readRematrix reads which bands contain the sum and the difference of the two channels.
//
// Parameters:
//   - block: the index of the block.
func (d *decoder[T, O]) readRematrix(block int) {
	r := &d.bits
	if !(d.header.IsEnhanced() && block == 0) && !r.Flag() {
		if block == 0 {
			d.rematrixCount = 0 // FFmpeg shows a warning, and it decodes the block.
		}
		return
	}
	d.rematrixCount = 4
	if start := d.channels[coupling].start; d.hasCoupling[block] && start <= 61 {
		d.rematrixCount = 3
		if start == 37 {
			d.rematrixCount = 2
		}
	} else if d.extension.inUse && d.extension.start <= 61 {
		d.rematrixCount = 3
	}
	for i := range d.rematrixCount {
		d.rematrixFlags[i] = r.Flag()
	}
}

// readExponents reads the bandwidths and the exponents.
//
// Parameters:
//   - block: the index of the block.
//   - s: the stages of the bit allocation. The function changes them.
func (d *decoder[T, O]) readExponents(block int, s *stages) error {
	r, low := &d.bits, d.lowChannel()
	strategies := &d.strategies[block]
	first := d.firstChannel(block)
	for i := first; i <= d.header.Channels; i++ {
		if !d.header.IsEnhanced() {
			size := 2
			if i == low {
				size = 1
			}
			strategies[i] = uint8(r.Bits(size))
		}
		if strategies[i] != 0 {
			s[i] = newLevels
		}
	}
	for i := 1; i < low; i++ {
		c := &d.channels[i]
		c.start = 0
		if strategies[i] == 0 {
			continue
		}
		last := c.end
		switch {
		case c.isCoupled:
			c.end = d.channels[coupling].start
		case c.isExtended:
			c.end = d.extension.start
		default:
			code := int(r.Bits(6))
			if code > 60 {
				return fmt.Errorf("bandwidth code = %d > 60: %w", code, avutil.ErrInvalidData)
			}
			c.end = 3*code + 73
		}
		size := 3 << (strategies[i] - 1)
		c.exponentGroups = (c.end + size - 4) / size
		if block > 0 && c.end != last {
			s.raiseAll()
		}
	}
	if c := &d.channels[coupling]; first == coupling && strategies[coupling] != 0 {
		c.exponentGroups = (c.end - c.start) / (3 << (strategies[coupling] - 1))
	}
	for i := first; i <= d.header.Channels; i++ {
		if strategies[i] == 0 {
			continue
		}
		if err := d.channels[i].readExponents(r, strategies[i], i == coupling); err != nil {
			return err
		}
		if i != coupling && i != low {
			r.Skip(2) // The range of the gain.
		}
	}
	return nil
}

// readAllocation reads the parameters of the bit allocation.
//
// Parameters:
//   - block: the index of the block.
//   - s: the stages of the bit allocation. The function changes them.
func (d *decoder[T, O]) readAllocation(block int, s *stages) error {
	r, a, isEnhanced := &d.bits, &d.allocation, d.header.IsEnhanced()
	used := d.channels[:d.header.Channels+1]
	first := d.firstChannel(block)
	if d.hasAllocation {
		if r.Flag() {
			a.slowDecay = int(slowDecays[r.Bits(2)]) >> a.rateShift
			a.fastDecay = int(fastDecays[r.Bits(2)]) >> a.rateShift
			a.slowGain, a.decibelsPerBit = int(slowGains[r.Bits(2)]), int(decibelsPerBit[r.Bits(2)])
			a.floor = int(floors[r.Bits(3)])
			for i := first; i < len(used); i++ {
				s.raise(i, newMask)
			}
		} else if block == 0 {
			return fmt.Errorf("new bit allocation info must be present in block 0: %w", avutil.ErrInvalidData)
		}
	}
	if !isEnhanced || block == 0 {
		if d.snrStrategy != 0 && r.Flag() {
			d.readRatios(block, s)
		} else if !isEnhanced && block == 0 {
			return fmt.Errorf("new snr offsets must be present in block 0: %w", avutil.ErrInvalidData)
		}
	}
	if d.hasFastGain && r.Flag() {
		for i := first; i < len(used); i++ {
			d.readFastGain(block, i, s)
		}
	} else if isEnhanced && block == 0 {
		for i := first; i < len(used); i++ {
			used[i].fastGain = int(fastGains[4])
		}
	}
	if d.header.FrameType == Independent && r.Flag() {
		r.Skip(10) // A ratio for the conversion to AC-3.
	}
	if d.hasCoupling[block] {
		if d.isFirstLeak || r.Flag() {
			fast, slow := int(r.Bits(3)), int(r.Bits(3))
			if block > 0 && (fast != a.couplingFastLeak || slow != a.couplingSlowLeak) {
				s.raise(coupling, newMask)
			}
			a.couplingFastLeak, a.couplingSlowLeak = fast, slow
		} else if !isEnhanced && block == 0 {
			return fmt.Errorf("new coupling leak info must be present in block 0: %w", avutil.ErrInvalidData)
		}
		d.isFirstLeak = false
	}
	if d.hasDeltas && r.Flag() {
		return d.readDeltas(first, s)
	}
	if block == 0 {
		for i := range used {
			used[i].deltas.mode = deltaNone
		}
	}
	return nil
}

// readRatios reads the ratios of the signal to the noise, and for AC-3 also the fast gains.
//
// Parameters:
//   - block: the index of the block.
//   - s: the stages of the bit allocation. The function changes them.
func (d *decoder[T, O]) readRatios(block int, s *stages) {
	r := &d.bits
	coarse, ratio := (int(r.Bits(6))-15)<<4, 0
	first := d.firstChannel(block)
	for i := first; i <= d.header.Channels; i++ {
		if i == first || d.snrStrategy == 2 {
			ratio = (coarse + int(r.Bits(4))) << 2
		}
		if c := &d.channels[i]; c.ratio != ratio {
			c.ratio = ratio
			if block > 0 {
				s.raise(i, newPointers)
			}
		}
		if !d.header.IsEnhanced() {
			d.readFastGain(block, i, s)
		}
	}
}

// readFastGain reads the fast gain of a channel.
//
// Parameters:
//   - block: the index of the block.
//   - channel: the index of the channel.
//   - s: the stages of the bit allocation. The function changes them.
func (d *decoder[T, O]) readFastGain(block, channel int, s *stages) {
	gain, c := int(fastGains[d.bits.Bits(3)]), &d.channels[channel]
	if block > 0 && gain != c.fastGain {
		s.raise(channel, newMask)
	}
	c.fastGain = gain
}

// readDeltas reads the corrections of the masks.
//
// Parameters:
//   - first: the index of the first channel.
//   - s: the stages of the bit allocation. The function changes them.
func (d *decoder[T, O]) readDeltas(first int, s *stages) error {
	r, low := &d.bits, d.lowChannel()
	for i := first; i < low; i++ {
		mode := int(r.Bits(2))
		if mode == deltaReserved {
			return fmt.Errorf("delta bit allocation strategy reserved: %w", avutil.ErrInvalidData)
		}
		d.channels[i].deltas.mode = mode
		s.raise(i, newMask)
	}
	for i := first; i < low; i++ {
		c := &d.channels[i].deltas
		if c.mode != deltaNew {
			continue
		}
		c.count = int(r.Bits(3)) + 1
		for j := range c.count {
			c.offsets[j], c.lengths[j], c.values[j] = uint8(r.Bits(5)), uint8(r.Bits(4)), uint8(r.Bits(3))
		}
	}
	return nil
}
