// The headers of H.264 slices
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from encoder/encoder.c in x264 core 165, commit b35605ac.

package x264

// initHeader fills the header of the slices of a picture.
//
// Parameters:
//   - idr: the number of the IDR picture, or -1 for other pictures.
//   - quantizer: the quantizer of the picture.
func (h *coder[P]) initHeader(idr, quantizer int) {
	s, p, mb := &h.header, h.param, &h.mb
	s.first, s.last, s.number, s.mbaff, s.idrID = 0, mb.count-1, h.frameNumber, p.Interlaced, idr
	mb.directWrite = p.Analysis.Direct == DirectAuto && p.BFrames > 0 && (p.Rate.WriteStatistics || !p.Rate.ReadStatistics)
	if !mb.directRead && s.kind == sliceB {
		switch {
		case h.references[1][0].firstPOC != h.references[0][0].poc:
			mb.directWrite, s.directSpatial = false, true
		case mb.directWrite:
			s.directSpatial = h.totals.directScores[1] > h.totals.directScores[0]
		default:
			s.directSpatial = p.Analysis.Direct == DirectSpatial
		}
	}
	s.overrideCounts, s.counts, s.reorder = false, [2]int{1, 1}, h.reordered
	for list, reorder := range s.reorder {
		if !reorder {
			continue
		}
		number := s.number
		for i := range h.referenceCounts[list] {
			next := h.references[list][i].number
			s.order[list][i].operation = toInt(next > number)
			s.order[list][i].argument = (abs(next-number) - 1) & (1<<h.sps.numberBits - 1)
			number = next
		}
	}
	s.cabacTable = p.CABACInit
	s.quantizer = min(quantizer, maxQuantizerSpec[P]())
	s.deltaQuantizer = s.quantizer - h.pps.quantizer
	// The filter has no effect if the quantizer is small.
	threshold := quantizer + 2*min(p.DeblockAlpha, p.DeblockBeta)
	if p.Deblock && (mb.variableQuantizer || 15 < threshold) {
		s.disableDeblocking = pick(p.SlicedThreads, 2, 0)
	} else {
		s.disableDeblocking = 1
	}
	s.alphaC0Offset, s.betaOffset = 2*p.DeblockAlpha, 2*p.DeblockBeta
}

// writeRemovals writes the reference pictures that the decoder removes.
//
// Parameters:
//   - w: gets the data.
func (s *sliceHeader) writeRemovals(w *bitWriter) {
	w.Flag(s.removals > 0)
	if s.removals == 0 {
		return
	}
	for _, r := range s.remove[:s.removals] {
		w.numbers(1, r.difference-1)
	}
	w.unsigned(0)
}

// writeWeights writes the weights of the reference pictures.
//
// Parameters:
//   - w: gets the data.
//   - chroma: the stream has chroma.
func (s *sliceHeader) writeWeights(w *bitWriter, chroma bool) {
	first := &s.weights[0]
	s.weighted = first[0].active || first[1].active || first[2].active
	w.unsigned(int(first[0].denom))
	if chroma {
		w.unsigned(int(first[1].denom))
	}
	write := func(present bool, list []weight) {
		w.Flag(present)
		for i := range list {
			if present {
				w.signed(int(list[i].scale))
				w.signed(int(list[i].offset))
			}
		}
	}
	for i := range s.counts[0] {
		weights := &s.weights[i]
		write(weights[0].active, weights[:1])
		if chroma {
			write(weights[1].active || weights[2].active, weights[1:])
		}
	}
}

// writeHeader writes the header of a slice.
//
// Parameters:
//   - w: gets the data.
func (h *coder[P]) writeHeader(w *bitWriter) {
	s, sps, pps := &h.header, h.sps, h.pps
	first := s.first
	if s.mbaff {
		x, y := s.first%sps.width, s.first/sps.width
		first = (2*x + sps.width*(y&^1) + y&1) >> 1
	}
	w.numbers(first, int(s.kind)+5, pps.id) // All slices of the picture have the same type, thus the type is plus five.
	w.Bits(sps.numberBits, uint32(s.number))
	if !sps.progressive {
		w.Flag(false)
	}
	if s.idrID >= 0 {
		w.unsigned(s.idrID)
	}
	if sps.pocType == 0 {
		w.Bits(sps.pocBits, uint32(s.poc))
		if pps.pictureOrder {
			w.signed(s.bottomDifference)
		}
	}
	if s.kind == sliceB {
		w.Flag(s.directSpatial)
	}
	lists := [3]int{sliceP: 1, sliceB: 2, sliceI: 0}[s.kind]
	if lists > 0 {
		w.Flag(s.overrideCounts)
		for _, count := range s.counts[:lists] {
			if s.overrideCounts {
				w.unsigned(count - 1)
			}
		}
	}
	for list, reorder := range s.reorder[:lists] {
		w.Flag(reorder)
		if reorder {
			for _, o := range s.order[list][:s.counts[list]] {
				w.numbers(o.operation, o.argument)
			}
			w.unsigned(3)
		}
	}
	s.weighted = false
	if pps.weighted && s.kind == sliceP {
		s.writeWeights(w, sps.chroma != chroma400)
	}
	if h.unitPriority != priorityDisposable {
		if s.idrID >= 0 {
			w.Bits(2, 0)
		} else {
			s.writeRemovals(w)
		}
	}
	if pps.cabac && s.kind != sliceI {
		w.unsigned(s.cabacTable)
	}
	w.signed(s.deltaQuantizer)
	w.unsigned(s.disableDeblocking)
	if s.disableDeblocking != 1 {
		w.signed(s.alphaC0Offset >> 1)
		w.signed(s.betaOffset >> 1)
	}
}
