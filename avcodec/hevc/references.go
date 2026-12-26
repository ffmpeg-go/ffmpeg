// HEVC reference pictures
// Copyright (C) 2012 - 2013 Guillaume Martres
// Copyright (C) 2012 - 2013 Mickael Raulet
// Copyright (C) 2012 - 2013 Gildas Cocherel
// Copyright (C) 2012 - 2013 Wassim Hamidouche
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

// Ported to Go from libavcodec/hevc/refs.c and hevc/hevcdec.c in FFmpeg 9.1.

package hevc

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/progress"
)

// These are the groups of references of a picture.
const (
	setBefore = iota // The pictures before the current one in the output sequence.
	setAfter
	setFar   // The long-term references.
	setOther // Only subsequent pictures use these references.
	setCount
)

// referenceSets has the references of a picture.
type referenceSets [setCount][]reference

// buffer has the pictures that the decoder keeps for the output or as references.
type buffer struct {
	pictures []*picture // All pictures. The decoder uses the memory of the others again.
	sets     referenceSets
}

// find returns the picture at a position in the output sequence, or nil.
//
// Parameters:
//   - order: the position.
//   - mask: the bits of the position that are known.
//   - current: the current picture. The function ignores it if only some bits are known.
func (b *buffer) find(order int32, mask int32, current *picture) *picture {
	for _, p := range b.pictures {
		if p.keep != 0 && p.order&mask == order && (mask == -1 || p != current) {
			return p
		}
	}
	return nil
}

// clearReferences removes all pictures from the references.
func (b *buffer) clearReferences() {
	for _, p := range b.pictures {
		p.keep &= keepForOutput | damaged
		p.forgetDamage()
	}
}

// forgetDamage removes the mark for damage if there is no reason to keep the picture.
func (p *picture) forgetDamage() {
	if p.keep == damaged {
		p.keep = 0
	}
}

// next returns the picture for the user that is first in the output sequence, if there are too many pictures. If not, the result
// is nil.
//
// Parameters:
//   - mostWaiting: the largest number of pictures that can wait for the output.
//   - mostKept: the largest number of pictures in the buffer.
func (b *buffer) next(mostWaiting, mostKept int) (first *picture) {
	waiting, kept := 0, 0
	for _, p := range b.pictures {
		if p.keep == 0 {
			continue
		}
		kept++
		if p.keep&keepForOutput != 0 {
			waiting++
			if first == nil || p.order < first.order {
				first = p
			}
		}
	}
	if waiting > mostWaiting || waiting > 0 && kept > mostKept {
		first.keep &^= keepForOutput
		first.forgetDamage()
		return first
	}
	return nil
}

// wantedReference is a reference that the header of a slice asks for.
type wantedReference struct {
	set         int
	order, mask int32 // The position in the output sequence, and the known bits of the position.
	far         bool
}

// wantedReferences returns the references that the header of a slice asks for.
//
// Parameters:
//   - h: the header.
//   - sps: the parameter set.
//   - order: the position of the current picture in the output sequence.
func wantedReferences(h *RawSlice, sps *RawSPS, order int) (list []wantedReference, err error) {
	if h.NALUnitType == unitInstantRefresh || h.NALUnitType == unitInstantLast {
		return nil, nil
	}
	set := &h.ShortTermRefPicSet
	if h.ShortTermRefPicSetSPSFlag {
		if h.ShortTermRefPicSetIdx >= len(sps.ShortTermRefPicSets) {
			return nil, invalid("number of a set of references")
		}
		set = &sps.ShortTermRefPicSets[h.ShortTermRefPicSetIdx]
	}
	add := func(pictures []RawRefPic, sign, used int) {
		position := order
		for _, p := range pictures {
			position += sign * (p.DeltaPOCMinus1 + 1)
			to := used
			if !p.UsedByCurrPicFlag {
				to = setOther
			}
			list = append(list, wantedReference{to, int32(position), -1, false})
		}
	}
	add(set.Negative, -1, setBefore)
	add(set.Positive, 1, setAfter)

	size := 1 << uint(sps.Log2MaxPicOrderCntLsbMinus4+4)
	cycles := 0
	for i := range h.NumLongTermSPS + h.NumLongTermPics {
		p := &h.LongTerm[i]
		low, isUsed := p.POCLsb, p.UsedByCurrPicFlag
		if i < h.NumLongTermSPS {
			known := &sps.LongTermRefPics[p.LtIdxSPS]
			low, isUsed = known.POCLsb, known.UsedByCurrPicFlag
		}
		if i == h.NumLongTermSPS {
			cycles = 0
		}
		w := wantedReference{setFar, int32(low), int32(size - 1), true}
		if !isUsed {
			w.set = setOther
		}
		if p.DeltaPOCMsbPresentFlag {
			cycles += p.DeltaPOCMsbCycle
			w.order, w.mask = int32(low+order-cycles*size-h.PicOrderCntLsb), -1
		}
		list = append(list, w)
	}
	return list, nil
}

// These are special values of [decoder.recovery].
const (
	recoveryUnknown = math.MaxInt32 // The stream started at a picture that is not a point of random access.
	recoveryEnd     = math.MinInt32 // All pictures are correct.
)

// findReferences finds the references of the current picture. It makes the pictures that are not available, and releases the
// pictures that are not necessary.
//
// Parameters:
//   - h: the header of the first slice.
//   - l: the layout of the picture.
//   - isRandomAccess: true if decoding can start at the picture.
func (d *decoder) findReferences(h *RawSlice, l *layout, isRandomAccess bool) error {
	b, current := &d.buffer, d.current
	list, err := wantedReferences(h, l.sps, int(current.order))
	if err != nil {
		return err
	}
	for _, p := range b.pictures {
		if p.keep&keepAbsent != 0 {
			p.keep = 0
		}
	}
	b.sets = referenceSets{}
	defer func() {
		for _, p := range b.pictures {
			if p != current {
				p.keep &^= keepNear | keepFar
			}
		}
		for _, set := range b.sets {
			for _, r := range set {
				if r.far {
					r.picture.keep |= keepFar
				} else {
					r.picture.keep |= keepNear
				}
			}
		}
		for _, p := range b.pictures {
			p.forgetDamage()
		}
	}()
	for _, w := range list {
		p := b.find(w.order, w.mask, current)
		if p == current {
			return invalid("position of a reference")
		}
		if !isRandomAccess && w.set != setOther && !d.isRecovering() && (p == nil || p.keep&(damaged|keepAbsent) != 0) {
			if !d.settings.showDamaged {
				return invalid("position of a reference")
			}
			current.keep |= damaged
		}
		if p == nil {
			p = d.newPicture(l)
			p.fill(l.depth)
			p.order, p.keep = w.order, keepAbsent
			p.rows.Report(progress.All)
		}
		b.sets[w.set] = append(b.sets[w.set], reference{p, p.order, w.far})
	}
	return nil
}
