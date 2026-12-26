// The slices with parts of MPEG-4 part 2
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2010 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg4videodec.c in FFmpeg 9.1.

package mpegdec

import (
	"errors"

	"github.com/avsuite-go/ffmpeg/avcodec/conceal"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the markers between the first part and the second part of a slice, and their sizes.
const (
	meanMarker       = 0x6B001 // In an I-picture.
	meanMarkerSize   = 19
	motionMarker     = 0x1F001 // In the other pictures.
	motionMarkerSize = 17
)

// errPart tells that a part of a slice is damaged.
var errPart = errors.New("damaged part of a slice")

// startSlice implements [format]. If the slice has parts, the method reads those before the coefficients.
func (d *mpeg4) startSlice() error {
	if !d.isParted {
		return nil
	}
	quantizer := d.quantizer
	if err := d.readParts(); err != nil {
		return err
	}
	d.isFirstLine, d.x, d.y = true, d.startX, d.startY
	d.setQuantizer(quantizer)
	return nil
}

// readParts reads the first two parts of a slice. The first one has the types and the motion, and for an I-picture the mean values.
// The second one has the other properties.
func (d *mpeg4) readParts() error {
	first := d.startY*d.mbWidth + d.startX
	isIntra := d.picture == avutil.PictureI
	parts, read := conceal.Motion, d.readFirstPredicted
	marker, size, stuffing := uint32(motionMarker), motionMarkerSize, 10
	if isIntra {
		parts, read = conceal.Motion|conceal.Means, d.readFirstIntra
		marker, size, stuffing = meanMarker, meanMarkerSize, 9
	}
	count, ok := d.eachMacroblock(d.mbWidth*d.mbHeight, read)
	if !ok || count == 0 || first+count > d.mbWidth*d.mbHeight {
		d.status.AddParts(first, d.y*d.mbWidth+d.x, 0, parts)
		return errPart
	}
	d.remaining = count
	for d.r.Peek(stuffing) == 1 {
		d.r.Skip(stuffing)
	}
	if d.r.Bits(size) != marker {
		return errPart
	}
	d.status.AddParts(first, first+count-1, parts, 0)

	read = d.readSecondPredicted
	if isIntra {
		read = d.readSecondIntra
	}
	d.x, d.y, d.isFirstLine = d.startX, d.startY, true
	_, ok = d.eachMacroblock(count, read)
	if d.picture == avutil.PictureP {
		if ok {
			d.status.AddParts(first, first+count-1, conceal.Means, 0)
		} else {
			d.status.AddParts(first, d.mb, 0, conceal.Means)
		}
	}
	if !ok {
		return errPart
	}
	return nil
}

// eachMacroblock reads one part of a slice. It returns the number of macroblocks before the end of the part, and false if a
// macroblock is damaged.
//
// Parameters:
//   - most: the largest number of macroblocks.
//   - read: reads a macroblock. The result is resultEnd if there is none.
func (d *mpeg4) eachMacroblock(most int, read func() result) (count int, ok bool) {
	for ; d.y < d.mbHeight; d.y++ {
		for ; d.x < d.mbWidth; d.x++ {
			if count == most {
				return count, true
			}
			d.goTo(d.x, d.y)
			if d.x == d.startX && d.y == d.startY+1 {
				d.isFirstLine = false
			}
			switch read() {
			case resultEnd:
				return count, true
			case resultError:
				return count, false
			}
			count++
		}
		d.x = 0
	}
	return count, true
}

// readFirstIntra reads a macroblock in the first part of an I-picture.
func (d *mpeg4) readFirstIntra() result {
	code := intraTypeStuffing
	for code == intraTypeStuffing {
		if d.r.Peek(meanMarkerSize) == meanMarker {
			return resultEnd
		}
		code = int(d.r.VLC(intraTypes()))
	}
	if code < 0 {
		return resultError
	}
	d.patterns[d.mb], d.current.kinds[d.mb] = uint8(code&3), kindIntra
	if code&intraTypeQuantizer != 0 {
		d.readQuantizer()
	}
	return d.readMeans()
}

// readMeans reads the quantizer and the mean values of an intra macroblock.
func (d *mpeg4) readMeans() result {
	d.current.quantizers[d.mb], d.isIntra[d.mb] = uint8(d.quantizer), true
	var directions uint8
	for n := range d.blocks {
		mean, isAbove := d.readMean(n)
		if mean < 0 {
			return resultError
		}
		if directions <<= 1; isAbove {
			directions |= 1
		}
	}
	d.directions[d.mb] = directions
	return resultNext
}

// readFirstPredicted reads a macroblock in the first part of the other pictures.
func (d *mpeg4) readFirstPredicted() result {
	r, k := &d.r, &d.current.kinds[d.mb]
	code := typeStuffing
	for code == typeStuffing {
		if r.Peek(motionMarkerSize) == motionMarker {
			return resultEnd
		}
		if r.Flag() {
			var v point
			if *k = kindSkip | kindForward; d.headers.HasGlobalMotion() {
				*k |= kindGlobal
				v = d.averageVector()
			}
			d.setVectors(0, v)
			d.resetIntra()
			return resultNext
		}
		code = int(r.VLC(interTypes()))
	}
	if code < 0 {
		return resultError
	}
	d.patterns[d.mb] = uint8(code & (typeQuantizer | 3))
	if code&typeIntra != 0 {
		*k, d.isIntra[d.mb] = kindIntra, true
		d.setVectors(0, point{})
		return resultNext
	}
	d.resetIntra()
	if code&typeFour != 0 {
		d.isGlobal = false
		*k = kindFour | kindForward
		if !d.readFour() {
			return resultError
		}
		return resultNext
	}
	if d.isGlobal = d.headers.HasGlobalMotion() && r.Flag(); d.isGlobal {
		*k = kindGlobal | kindForward
		d.setVectors(0, d.averageVector())
		return resultNext
	}
	v, ok := d.readForward(d.predictVector(0, 0))
	if !ok {
		return resultError
	}
	*k = kindForward
	d.setVectors(0, v)
	return resultNext
}

// readSecondIntra reads an intra macroblock in the second part.
func (d *mpeg4) readSecondIntra() result {
	predictsAC, luma := d.r.Flag(), int(d.r.VLC(lumaPatterns()))
	if luma < 0 {
		return resultError
	}
	d.patterns[d.mb] |= uint8(luma << 2)
	if predictsAC {
		d.current.kinds[d.mb] |= kindACPredicted
	}
	return resultNext
}

// readSecondPredicted reads a macroblock in the second part of a P-picture.
func (d *mpeg4) readSecondPredicted() result {
	k, pattern := d.current.kinds[d.mb], &d.patterns[d.mb]
	if k.has(kindSkip) {
		d.current.quantizers[d.mb], *pattern = uint8(d.quantizer), 0
		return resultNext
	}
	hasQuantizer := *pattern&typeQuantizer != 0
	*pattern &= 3
	if !k.has(kindIntra) {
		luma := int(d.r.VLC(lumaPatterns()))
		if luma < 0 {
			return resultError
		}
		*pattern |= uint8(luma^15) << 2
	} else if d.readSecondIntra() != resultNext {
		return resultError
	}
	if hasQuantizer {
		d.readQuantizer()
	}
	d.current.quantizers[d.mb] = uint8(d.quantizer)
	if k.has(kindIntra) {
		return d.readMeans()
	}
	return resultNext
}

// readLastPart reads the coefficients of a macroblock. The other parts are complete.
func (d *mpeg4) readLastPart() result {
	k := d.current.kinds[d.mb]
	d.hasMeanCodes = d.quantizer < d.headers.MeanLimit
	if q := int(d.current.quantizers[d.mb]); q != d.quantizer {
		d.setQuantizer(q)
	}
	d.intra, d.predictsAC = k.has(kindIntra), k.has(kindACPredicted)
	for n, at := range d.at[:4] {
		d.vectors[0][n] = d.current.vectors[0][at].point()
	}
	if k.has(kindFour) {
		d.parts = kindFour
	}
	if k.has(kindSkip) {
		d.isGlobal = d.headers.HasGlobalMotion()
		d.isCoded, d.current.skipped[d.mb] = d.isGlobal, !d.isGlobal
		d.noCoefficients()
	} else {
		d.clearBlocks()
		for n := range d.blocks {
			if !d.readCoefficients(n, d.patterns[d.mb]<<n&32 != 0) {
				return resultError
			}
		}
	}
	d.remaining--
	end := d.findMarker()
	switch {
	case d.remaining <= 0 && end != 0:
		return resultEnd
	case d.remaining <= 0:
		return resultTooFar
	case end != 0 && d.mb+1 < len(d.patterns) && d.patterns[d.mb+1] != 0:
		return resultEnd
	}
	return resultNext
}
