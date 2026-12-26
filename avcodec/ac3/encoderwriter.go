// Bitstream of the AC-3 and E-AC-3 encoders
// Copyright (c) 2000 Fabrice Bellard
// Copyright (c) 2006-2011 Justin Ruggles <justin.ruggles@gmail.com>
// Copyright (c) 2006-2010 Prakash Punnoor <prakash@punnoor.de>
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

// Ported to Go from libavcodec/ac3enc.c and libavcodec/eac3enc.c in FFmpeg 9.1.

package ac3

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// write writes a frame without its end.
//
// Parameters:
//   - w: the writer.
//   - hasMantissas: false to ignore the mantissas. The encoder then uses only the size of the result.
func (e *encoder) write(w *bitio.Writer, hasMantissas bool) {
	if e.isEnhanced {
		e.writeEnhancedHeader(w)
	} else {
		e.writeHeader(w)
	}
	for block := range e.blockCount {
		e.writeBlock(w, block)
		if hasMantissas {
			e.quantize(block)
			e.writeMantissas(w, block)
		}
	}
}

// writeHeader writes the header of a frame of AC-3.
//
// Parameters:
//   - w: the writer.
func (e *encoder) writeHeader(w *bitio.Writer) {
	w.Bits(16, 0x0B77)
	w.Bits(16, 0) // The function addChecks writes this check.
	w.Bits(2, uint32(e.rateCode))
	w.Bits(6, uint32(e.bitRateCode*2+(e.size-e.smallSize)/2))
	w.Bits(5, uint32(e.version))
	w.Bits(3, e.serviceCode())
	w.Bits(3, uint32(e.mode))
	if e.hasCenter() {
		w.Bits(2, uint32(e.center.code))
	}
	if e.hasSurround() {
		w.Bits(2, uint32(e.surround.code))
	}
	if e.mode == ModeStereo {
		w.Bits(2, uint32(e.surroundMode))
	}
	w.Flag(e.hasLow)
	e.metadata.write(w, e.version)
	w.Bits(1, 0) // There is no more information.
}

// writeEnhancedHeader writes the header of a frame of E-AC-3.
//
// Parameters:
//   - w: the writer.
func (e *encoder) writeEnhancedHeader(w *bitio.Writer) {
	w.Bits(16, 0x0B77)
	w.Bits(2, uint32(Independent))
	w.Bits(3, 0) // The number of the substream.
	w.Bits(11, uint32(e.size/2-1))
	w.Bits(2, uint32(e.rateCode))
	w.Bits(2, uint32(e.blockCountCode))
	w.Bits(3, uint32(e.mode))
	w.Flag(e.hasLow)
	w.Bits(5, uint32(e.version))
	e.metadata.writeEnhanced(w, &e.channelFormat)
	if e.blockCount != maxBlocks {
		w.Flag(e.packets%maxBlocks == 0) // Conversion to AC-3 can start at this frame.
	}
	w.Bits(1, 0) // There is no more information.

	if e.blockCount == maxBlocks {
		w.Flag(!e.usesFrameCodes)
		w.Bits(1, 0) // There is no adaptive hybrid transform.
	}
	w.Bits(2, 0) // The frame has one ratio of the signal to the noise.
	// These flags are for the transient noise, the block switch, the dither, the parameters of the mask, the fast gain, the
	// corrections of the mask, the unused data and the spectral extension.
	w.Bits(8, 0)
	if e.mode > ModeMono {
		w.Flag(e.usesCoupling)
		w.Bits(e.blockCount-1, 0) // The other blocks use the same strategy.
	}

	// writeCodes writes the codes of the strategies for all blocks.
	writeCodes := func(first int) {
		for i := first; i <= e.full; i++ {
			w.Bits(5, uint32(e.channels[i].frameCode))
		}
	}
	if e.usesFrameCodes {
		writeCodes(e.firstChannel())
	} else {
		for block := range e.blockCount {
			e.writeStrategies(w, block)
		}
	}
	if e.hasLow {
		for block := range e.blockCount {
			w.Bits(1, uint32(e.channels[e.count].strategies[block]))
		}
	}
	// These are the strategies for a conversion to AC-3.
	switch {
	case e.blockCount != maxBlocks:
		w.Bits(1, 0)
	case e.usesFrameCodes:
		writeCodes(1)
	default:
		w.Bits(5*e.full, 0)
	}
	w.Bits(10, uint32(e.offset))
	if e.blockCount > 1 {
		w.Bits(1, 0) // There are no positions of the blocks.
	}
}

// writeStrategies writes the strategies for the exponents in one block, but not that of the low-frequency channel.
//
// Parameters:
//   - w: the writer.
//   - block: the block.
func (e *encoder) writeStrategies(w *bitio.Writer, block int) {
	for i := e.firstChannel(); i <= e.full; i++ {
		w.Bits(2, uint32(e.channels[i].strategies[block]))
	}
}

// writeBlock writes a block without its mantissas.
//
// Parameters:
//   - w: the writer.
//   - block: the block.
func (e *encoder) writeBlock(w *bitio.Writer, block int) {
	isFirst, isPlain := block == 0, !e.isEnhanced
	if isPlain {
		w.Bits(e.full, 0)           // All channels have the long transform.
		w.Bits(e.full, 1<<e.full-1) // All channels have noise for the mantissas without bits.
	}
	w.Bits(1, 0) // There is no gain for the dynamic range.
	if e.isEnhanced {
		w.Bits(1, 0) // There is no spectral extension.
	} else {
		w.Flag(isFirst) // The block has a new strategy for coupling.
		if isFirst {
			w.Flag(e.usesCoupling)
		}
	}
	if e.usesCoupling {
		if isFirst {
			e.writeCouplingStrategy(w)
		}
		e.writeCoordinates(w, block)
	}
	if e.mode == ModeStereo {
		b := &e.blocks[block]
		if isPlain || !isFirst {
			w.Flag(b.sendsRematrix)
		}
		if b.sendsRematrix {
			for _, isUsed := range b.rematrix[:e.rematrixCount] {
				w.Flag(isUsed)
			}
		}
	}
	e.writeExponents(w, block)
	if isPlain {
		w.Flag(isFirst) // The block has new parameters for the mask.
		if isFirst {
			w.Bits(2, slowDecayCode)
			w.Bits(2, fastDecayCode)
			w.Bits(2, slowGainCode)
			w.Bits(2, decibelsCode)
			w.Bits(3, floorCode)
		}
		w.Flag(isFirst) // The block has new offsets.
		if isFirst {
			w.Bits(6, uint32(e.offset>>4))
			for range e.sequence {
				w.Bits(4, uint32(e.offset))
				w.Bits(3, fastGainCode)
			}
		}
	} else {
		w.Bits(1, 0) // There is no offset for a conversion to AC-3.
	}
	if e.usesCoupling {
		if isPlain || !isFirst {
			w.Flag(isFirst)
		}
		if isFirst {
			w.Bits(6, 0) // The start values of the mask for the coupling channel.
		}
	}
	if isPlain {
		w.Bits(1, 0) // There are no corrections of the mask.
		w.Bits(1, 0) // There is no unused data.
	}
}

// writeCouplingStrategy writes the limits and the bands of the coupling channel.
//
// Parameters:
//   - w: the writer.
func (e *encoder) writeCouplingStrategy(w *bitio.Writer) {
	if e.isEnhanced {
		w.Bits(1, 0) // This is the usual coupling, and not the enhanced one.
	}
	if e.mode == ModeStereo {
		if !e.isEnhanced {
			w.Bits(2, 3) // The two channels use coupling.
		}
		w.Flag(e.usesPhases)
	} else {
		w.Bits(e.full, 1<<e.full-1)
	}
	c := &e.channels[coupling]
	start, end := (c.start-37)/12, (c.end-37)/12
	w.Bits(4, uint32(start))
	w.Bits(4, uint32(end-3))
	if e.isEnhanced {
		w.Bits(1, 0) // The bands have the usual structure.
		return
	}
	for _, isJoined := range usualCouplingBands[start+1 : end] {
		w.Bits(1, uint32(isJoined))
	}
}

// writeCoordinates writes the levels of the channels relative to the coupling channel.
//
// Parameters:
//   - w: the writer.
//   - block: the block.
func (e *encoder) writeCoordinates(w *bitio.Writer, block int) {
	b := &e.blocks[block]
	hasNew := false
	for i := 1; i <= e.full; i++ {
		if !e.isEnhanced || block > 0 {
			w.Flag(b.sendsCoupling[i])
		}
		if !b.sendsCoupling[i] {
			continue
		}
		hasNew = true
		c := &b.coordinates[i]
		w.Bits(2, uint32(c.common))
		for band := range e.couplingBands {
			w.Bits(4, uint32(c.exponents[band]))
			w.Bits(4, uint32(c.mantissas[band]))
		}
	}
	if e.usesPhases && hasNew {
		for _, isDifference := range e.phases {
			w.Flag(isDifference)
		}
	}
}

// writeExponents writes the exponents of all channels. In AC-3, their strategies come before them.
//
// Parameters:
//   - w: the writer.
//   - block: the block.
func (e *encoder) writeExponents(w *bitio.Writer, block int) {
	if !e.isEnhanced {
		e.writeStrategies(w, block)
		if e.hasLow {
			w.Bits(1, uint32(e.channels[e.count].strategies[block]))
		}
	}
	if !e.usesCoupling {
		for i := 1; i <= e.full; i++ {
			if e.channels[i].strategies[block] != reuse {
				w.Bits(6, uint32(e.bandwidthCode))
			}
		}
	}
	for i := e.firstChannel(); i <= e.count; i++ {
		c := &e.channels[i]
		strategy := c.strategies[block]
		if strategy == reuse {
			continue
		}
		groups := c.groups[block][:c.groupCount(strategy)+1]
		if i == coupling {
			w.Bits(4, uint32(groups[0]>>1))
		} else {
			w.Bits(4, uint32(groups[0]))
		}
		for _, group := range groups[1:] {
			w.Bits(7, uint32(group))
		}
		if i != coupling && i <= e.full {
			w.Bits(2, 0) // The range of the gain.
		}
	}
}

// writeMantissas writes the mantissas of a block.
//
// Parameters:
//   - w: the writer.
//   - block: the block.
func (e *encoder) writeMantissas(w *bitio.Writer, block int) {
	for _, i := range e.sequence {
		c := &e.channels[i]
		pointers, mantissas := &c.pointers[e.best][c.origins[block]], &e.mantissas[i]
		for j := c.start; j < c.end; j++ {
			pointer, v := pointers[j]&15, mantissas[j]
			if pointer == 0 || v == inGroup && quantizers[pointer].size > 1 {
				continue
			}
			w.Bits(int(quantizers[pointer].bits), uint32(v))
		}
	}
}

// checkPolynomial is the polynomial of the two checks. The lowest bit is for the power 0.
const checkPolynomial = 1<<16 | 1<<15 | 1<<2 | 1

// multiply multiplies two polynomials. The result is the remainder after a division by checkPolynomial.
//
// Parameters:
//   - a, b: the polynomials.
func multiply(a, b uint32) uint32 {
	c := uint32(0)
	for ; a != 0; a >>= 1 {
		if a&1 != 0 {
			c ^= b
		}
		if b <<= 1; b&(1<<16) != 0 {
			b ^= checkPolynomial
		}
	}
	return c
}

// firstPartSize returns the size of the part for which the first check of AC-3 is. It is 5/8 of the frame.
//
// Parameters:
//   - size: the size of the frame.
func firstPartSize(size int) int { return (size>>2 + size>>4) << 1 }

// inverseForCheck returns the factor for the first check. This check is at the start of its data, thus its value must
// compensate all bits after it.
//
// Parameters:
//   - size: the size of the frame.
func inverseForCheck(size int) uint32 {
	result, factor := uint32(1), uint32(checkPolynomial>>1)
	for n := 8*firstPartSize(size) - 16; n > 0; n >>= 1 {
		if n&1 != 0 {
			result = multiply(result, factor)
		}
		factor = multiply(factor, factor)
	}
	return result
}

// addChecks adds the two checks to a frame. E-AC-3 has only the second one.
//
// Parameters:
//   - frame: the frame.
func (e *encoder) addChecks(frame []byte) {
	first := 2
	if !e.isEnhanced {
		first = firstPartSize(len(frame))
		check := multiply(e.inverses[(e.size-e.smallSize)/2], checkOf(frame[4:first]))
		binary.BigEndian.PutUint16(frame[2:], uint16(check))
	}
	end := len(frame) - 2
	check := checkOf(frame[first:end])
	if check == 0x0B77 {
		// The check must not have the same value as the start of a frame. The bit before it is for this purpose.
		frame[end-1] ^= 1
		check ^= checkPolynomial & 0xFFFF
	}
	binary.BigEndian.PutUint16(frame[end:], uint16(check))
}

// checkOf calculates a check.
//
// Parameters:
//   - data: the bytes.
func checkOf(data []byte) uint32 { return crc.ANSI16.Update(0, data) & 0xFFFF }
