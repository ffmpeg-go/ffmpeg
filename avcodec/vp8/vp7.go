// Rules of VP7
// Copyright (C) 2010 David Conrad
// Copyright (C) 2010 Ronald S. Bultje
// Copyright (C) 2010 Fiona Glaser
// Copyright (C) 2012 Daniel Kang
// Copyright (C) 2014 Peter Ross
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

// Ported to Go from libavcodec/vp8.c in FFmpeg 9.1.

package vp8

import "github.com/avsuite-go/ffmpeg/avcodec/picture"

// vp7 is the [version] for VP7.
type vp7 struct{}

// rules implements [version].
func (vp7) rules() rules {
	return rules{
		above: 128, left: 128, vectorBits: 8,
		keySmallModes: [modeSmall]uint8{smallMean, smallGradient, smallGradient, smallGradient},
		endsAfterZero: true, alwaysHasMeans: true, keepsLeft: true, readsModesFirst: true, isOldFilter: true,
		transforms: &transforms7,
	}
}

// readHeader implements [version].
func (vp7) readHeader(d *decoder, data []byte) error {
	if len(data) < 4 {
		return picture.Invalid("size of the packet")
	}
	h, c := &d.header, &d.coder
	h.profile = data[0] >> 1 & 7
	if h.profile > 1 {
		return picture.Invalid("profile")
	}
	h.isKey, h.isHidden = data[0]&1 == 0, false
	size := little24(data) >> 4
	start := 4 - int(h.profile)
	if len(data) < start+size {
		return picture.Invalid("size of the header")
	}
	h.mover = mover{filters: &sixTaps}
	data, err := d.setCoder(data[start:], size)
	if err != nil {
		return err
	}

	width, height := d.Stream.Width, d.Stream.Height
	if h.isKey {
		width, height = c.Bits(12), c.Bits(12)
		c.Bits(4) // The scale, which FFmpeg ignores.
		vectors := firstVectorModel7
		d.startKey(&vectors)
		d.model.order = zigzag
	}
	if h.isKey || h.profile > 0 {
		d.means = [2]meanPredictor{}
	}
	for i := range h.features {
		f := &h.features[i]
		if f.enabled = c.Bit(128); !f.enabled {
			continue
		}
		f.present = uint8(c.Bits(8))
		for j := range f.index {
			f.index[j] = uint8(readOr(c, 8, 255))
		}
		if bits := int(featureSizes[h.profile][i]); bits > 0 {
			for range 4 {
				readOr(c, bits, 0)
			}
		}
	}
	h.isSegmented, h.hasSegments, h.hasChanges = false, false, false

	d.parts = d.parts[:0]
	if err := d.addPart(data, len(data)); err != nil {
		return err
	}
	if err := d.resize(width, height); err != nil {
		return err
	}
	d.readOldQuantizer()

	if !h.isKey {
		h.newGolden = noFrame
		if c.Bit(128) {
			h.newGolden = current
		}
		h.isOpposite[golden] = false
	}
	h.replacesPrevious, h.keepsModel = true, true
	canFade := true
	if h.profile > 0 {
		if h.keepsModel = c.Bit(128); !h.keepsModel {
			d.savedModel = d.model
		}
		if !h.isKey {
			canFade = c.Bit(128)
		}
	}
	if c.IsExhausted() {
		return picture.Invalid("end of the header")
	}
	slope, offset := 0, 0
	if canFade && c.Bit(128) {
		offset, slope = int(int8(c.Bits(8))), int(int8(c.Bits(8)))
	}
	if h.profile == 0 {
		h.isSimple = c.Bit(128)
	}
	if c.Bit(128) {
		for i := range d.model.order[1:] {
			d.model.order[1+i] = zigzag[c.Bits(4)]
		}
	}
	if h.profile > 0 {
		h.isSimple = c.Bit(128)
	}
	h.level, h.sharpness = c.Bits(6), c.Bits(3)
	d.readTokenModel()
	h.canSkip = false
	if !h.isKey {
		d.model.inter, d.model.other = uint8(c.Bits(8)), uint8(c.Bits(8))
		d.readModel(17)
	}
	if c.IsExhausted() {
		return picture.Invalid("end of the header")
	}
	if h.isKey || slope == 0 && offset == 0 {
		return nil
	}
	return d.fade(slope, offset)
}

// readOldQuantizer decodes the factors of the coefficients in VP7.
func (d *decoder) readOldQuantizer() {
	c := &d.coder
	base := c.Bits(7)
	next := func() int { return readOr(c, 7, base) }
	first, firstMean, otherMean, firstChroma, otherChroma := next(), next(), next(), next(), next()
	d.quantizers[0] = quantizer{
		luma:   [2]int32{int32(firstFactors7[first]), int32(otherFactors7[base])},
		means:  [2]int32{int32(firstMeanFactors7[firstMean]), int32(otherMeanFactors7[otherMean])},
		chroma: [2]int32{min(int32(firstFactors7[firstChroma]), 132), int32(otherFactors7[otherChroma])},
	}
}

// fade changes the brightness of the previous frame. Other references to this frame do not get the change.
//
// Parameters:
//   - slope: the part of a value that the function adds to it, in units of 1/256.
//   - offset: the number that it adds to all values.
func (d *decoder) fade(slope, offset int) error {
	old := d.references[previous]
	if old == nil || d.references[golden] == nil {
		return picture.Invalid("frame before the first key frame")
	}
	var values [256]uint8
	for i := range values {
		values[i] = uint8(min(max(i+i*slope>>8+offset, 0), 255))
	}
	r, err := d.newReference()
	if err != nil {
		return err
	}
	for i := range r.planes {
		from, to := &old.planes[i], &r.planes[i]
		for y := range to.Height {
			in, out := from.Pix[y*from.Stride:][:from.Width], to.Pix[y*to.Stride:][:from.Width]
			if i > 0 {
				copy(out, in)
				continue
			}
			for x, v := range in {
				out[x] = values[v]
			}
		}
	}
	list := d.references
	list[previous] = r
	d.replace(list)
	return nil
}

// readSegment implements [version].
func (vp7) readSegment(d *decoder, x, y int, m *macroblock) {
	m.segment = 0
	for i := range d.features {
		if f := &d.features[i]; f.enabled && d.coder.Bit(f.present) {
			d.coder.Tree(featureTree, f.index[:]) // FFmpeg does not use the value of the feature.
		}
	}
}

// partModel implements [version].
func (vp7) partModel(left, above vector) *[3]uint8 { return &partModel7 }

// readOther implements [version].
func (vp7) readOther(d *decoder) uint8 { return golden }

// readVector implements [version].
func (v vp7) readVector(d *decoder, x, y int, m *macroblock) {
	const zero, nearest, near = 0, 1, 2
	var vectors [3]vector
	var weights [3]uint8
	// The reference decoder has one more column after the frame. The distance to a block can be larger than this column. Then the
	// reference decoder finds a block at the other side of the frame.
	stride, first := d.columns+1, 0
	if d.profile == 0 {
		first = 1
	}
	for _, n := range nearBlocks7 {
		at := (y+int(n.y))*stride + x + int(n.x)
		kind := zero
		if at >= first && at%stride != d.columns {
			if w := d.macroblocks[d.index(at%stride, at/stride)].at(int(n.block)); w != (vector{}) {
				switch {
				case vectors[nearest] == (vector{}) || w == vectors[nearest]:
					kind = nearest
				case vectors[near] == (vector{}) || w == vectors[near]:
					kind = near
				default:
					continue
				}
				vectors[kind] = w
			}
		}
		weights[kind] += uint8(n.weight)
	}

	c := &d.coder
	switch {
	case !c.Bit(modeContexts7[weights[zero]][0]):
		m.setVector(modeStill, vector{})
	case !c.Bit(modeContexts7[weights[nearest]][1]):
		m.setVector(modeVector, vectors[nearest])
	case !c.Bit(modeContexts7[weights[near]][2]):
		m.setVector(modeVector, vectors[near])
	default:
		kind := near
		if weights[nearest] > weights[near] {
			kind = nearest
		}
		best := vectors[kind]
		if weights[zero] > weights[kind] {
			best = vector{}
		}
		if c.Bit(modeContexts7[weights[near]][3]) {
			at := d.index(x, y)
			d.readParted(v, &d.macroblocks[at-d.columns-1], &d.macroblocks[at-1], m, best)
			return
		}
		m.setVector(modeVector, d.readChange(best))
	}
}
