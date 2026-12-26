// The encoder for H.264 slices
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

import "math/bits"

// bitstreamMark has the state of the entropy coder before a macroblock. The encoder goes back to this state if it must encode the
// macroblock again.
type bitstreamMark struct {
	arithmetic  arithmeticCoder
	last        byte // A carry can change the last byte that the arithmetic coder wrote.
	writer      bitWriter
	skips       int
	stat        frameStatistics
	quantizer   int
	difference  int
	fieldFlag   bool
	vectorBits  int
	textureBits int
}

// sliceWriter writes one slice.
type sliceWriter[P sample] struct {
	*coder[P]
	skips     int // The number of skipped macroblocks since the last macroblock with data.
	startBits int
	mostBits  int  // The largest size of the slice, or zero.
	checked   int  // The number of bytes without escape bytes that the encoder counted.
	endOfPart int  // The last macroblock of the thread.
	planned   int  // The last macroblock of the slice if there is no limit for the size.
	overflow  bool // A macroblock can have levels without a code.
	deblock   bool

	size, code, minimum, row bitstreamMark
}

// mark keeps the state of the entropy coder.
//
// Parameters:
//   - m: gets the state.
//   - full: also keep the states of the contexts and the statistics. This is necessary if the slice continues after the restore.
func (s *sliceWriter[P]) mark(m *bitstreamMark, full bool) {
	if full {
		m.stat = s.stat
		m.quantizer, m.difference, m.fieldFlag = s.mb.lastQuantizer, s.mb.lastDifference, s.mb.fieldFlag
	} else {
		m.vectorBits, m.textureBits = s.stat.vectorBits, s.stat.textureBits
	}
	if !s.param.CABAC {
		m.writer, m.skips = s.units.bitWriter, s.skips
		return
	}
	a := &s.cabac.arithmeticCoder
	m.arithmetic.low, m.arithmetic.width, m.arithmetic.queue, m.arithmetic.outstanding = a.low, a.width, a.queue, a.outstanding
	m.arithmetic.data = a.data
	if len(a.data) > 0 {
		m.last = a.data[len(a.data)-1]
	}
	if full {
		m.arithmetic.states = a.states
	}
}

// restore goes back to a state of the entropy coder.
//
// Parameters:
//   - m: the state.
//   - full: refer to [sliceWriter.mark].
func (s *sliceWriter[P]) restore(m *bitstreamMark, full bool) {
	if full {
		s.stat = m.stat
		s.mb.lastQuantizer, s.mb.lastDifference, s.mb.fieldFlag = m.quantizer, m.difference, m.fieldFlag
	} else {
		s.stat.vectorBits, s.stat.textureBits = m.vectorBits, m.textureBits
	}
	if !s.param.CABAC {
		s.units.bitWriter, s.skips = m.writer, m.skips
		return
	}
	a := &s.cabac.arithmeticCoder
	a.low, a.width, a.queue, a.outstanding = m.arithmetic.low, m.arithmetic.width, m.arithmetic.queue, m.arithmetic.outstanding
	a.data = m.arithmetic.data
	if len(a.data) > 0 {
		a.data[len(a.data)-1] = m.last
	}
	if full {
		a.states = m.arithmetic.states
	}
}

// position returns the number of bits that the thread wrote.
func (s *sliceWriter[P]) position() int {
	if s.param.CABAC {
		return s.units.Len() + s.cabac.position()
	}
	return s.units.Len()
}

// completeBytes returns the bytes that the entropy coder will not change, for the search of escape bytes.
func (s *sliceWriter[P]) completeBytes() []byte {
	if s.param.CABAC {
		return s.cabac.data
	}
	// The reference encoder writes four bytes at a time.
	view := s.units.Writer
	return view.Bytes()[:s.units.Len()/32*4]
}

// start writes the header of the slice and prepares the entropy coder.
func (s *sliceWriter[P]) start() {
	p, mb, w := s.param, &s.mb, &s.units
	if p.SliceMaxSize > 0 {
		// The size includes the start code, the last bits and some escape bytes.
		reserve := unitOverhead - toInt(p.AnnexB && len(w.list) > 0) + 1 + toInt(p.CABAC) + 5
		s.mostBits = (p.SliceMaxSize - reserve) * 8
	}
	s.overflow = !p.CABAC && s.sps.profile < profileHigh
	s.deblock = s.filtersPicture()
	s.planned, s.endOfPart = s.header.last, s.sliceEnd*mb.width-1
	s.startBits = w.Len()
	w.begin(s.unitType, s.unitPriority)
	w.current.FirstMacroblock = s.header.first
	s.initThreadTables()

	mb.at = s.header.first
	s.header.quantizer = min(s.macroblockQuantizer(), maxQuantizerSpec[P]())
	s.header.deltaQuantizer = s.header.quantizer - s.pps.quantizer
	s.writeHeader(&w.bitWriter)
	if p.CABAC {
		for w.Len()&7 != 0 {
			w.Bits(1, 1)
		}
		w.Bytes()
		c := &s.cabac.arithmeticCoder
		table := pick(s.header.kind == sliceI, 0, s.header.cabacTable+1)
		c.states = contextStart(table, clip(s.header.quantizer-quantizerOffset[P](), 0, maxSpecQuantizer))
		c.data = c.data[:0]
		c.start()
		s.checked = 0
	} else {
		s.checked = w.Len() / 32 * 4
	}
	mb.lastQuantizer, mb.lastDifference, mb.fieldFlag = s.header.quantizer, 0, false
}

// filtersPicture tells if the deblocking filter operates on the picture.
func (h *coder[P]) filtersPicture() bool {
	return h.header.disableDeblocking != 1 && (h.output.kept || h.param.FullReconstruction || h.param.DumpFile != "")
}

// selectFields selects between a field pair and a frame pair of macroblocks.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (h *coder[P]) selectFields(x, y int) {
	mb, f := &h.mb, h.source
	if mb.adaptiveFields && y&1 == 0 {
		at, stride := f.at[0]+16*(x+y*f.stride), f.stride
		pix, rows := f.planes[0][at:], min(h.param.Height-16*y, 32)
		frame := verticalSAD(pix, stride, rows)
		field := verticalSAD(pix, 2*stride, rows>>1) + verticalSAD(pix[stride:], 2*stride, rows>>1)
		// Neighbors with the same type decrease the number of bits.
		if x > 0 {
			field += 512 - 1024*toInt(mb.fields[y*mb.stride+x-1])
		}
		if y > 0 {
			field += 512 - 1024*toInt(mb.fields[(y-1)*mb.stride+x])
		}
		mb.interlaced = field < frame
		if !mb.interlaced && y+2 == mb.height {
			h.expandPair(x)
		}
	}
	mb.fields[y*mb.stride+x] = mb.interlaced
}

// encode encodes and writes the current macroblock.
//
// Parameters:
//   - at: the index of the macroblock.
//   - y: the row of the macroblock.
func (s *sliceWriter[P]) encode(at, y int) {
	mb, c := &s.mb, &s.cabac
	s.encodeMacroblock()
	if s.param.CABAC {
		if at > s.header.first && !(s.header.mbaff && y&1 != 0) {
			c.terminal()
		}
		switch {
		case mb.kind.skip():
			c.skipFlag(true)
		default:
			if s.header.kind != sliceI {
				c.skipFlag(false)
			}
			c.macroblock()
		}
		return
	}
	for {
		if mb.kind.skip() {
			s.skips++
			return
		}
		if s.header.kind != sliceI {
			s.units.unsigned(s.skips)
			s.skips = 0
		}
		s.cavlc.macroblock()
		if !mb.overflow {
			return
		}
		// A level has no code. A larger quantizer decreases the levels.
		mb.quantizer++
		mb.chromaQuantizer = int(s.chromaQuantizer[mb.quantizer])
		mb.skipIntra, mb.skipMotion, mb.overflow = 0, false, false
		s.restore(&s.code, false)
		s.encodeMacroblock()
	}
}

// checkSize ends the slice if it is too large. It returns true if the slice is complete without the current macroblock.
//
// Parameters:
//   - at: the index of the macroblock.
//   - x, y: the position of the macroblock.
func (s *sliceWriter[P]) checkSize(at, x, y int) bool {
	total := s.position()
	if !s.param.CABAC {
		total += unsignedSize(s.skips)
	}
	data := s.completeBytes()
	for ; s.checked < len(data)-2; s.checked++ {
		if data[s.checked] == 0 && data[s.checked+1] == 0 && data[s.checked+2] <= 3 {
			s.mostBits -= 8
			s.checked++
		}
	}
	if total-s.startBits <= s.mostBits || s.mb.reencode {
		return false
	}
	if !s.newSlice(s.output) {
		s.mostBits = 0
		return false
	}
	p, last := s.param, &s.header.last
	if at <= s.endOfPart && s.endOfPart+1-at < p.SliceMinMacroblocks {
		// The next slice would be too short. Go back, and start the next slice sooner.
		if s.endOfPart-p.SliceMinMacroblocks < s.header.first+p.SliceMinMacroblocks {
			s.logf(LogWarning, "slice-max-size violated (frame %d, cause: slice-min-mbs)\n", s.frameIndex)
			s.mostBits = 0
			return false
		}
		s.restore(&s.minimum, false)
		*last = s.endOfPart - p.SliceMinMacroblocks
		s.mb.reencode = true
		return true
	}
	if at-toInt(s.header.mbaff)*s.mb.stride == s.header.first {
		*last = at
		return false
	}
	s.restore(&s.size, false)
	s.mb.reencode = true
	switch {
	case !s.header.mbaff:
		*last = at - 1
	case x > 0:
		*last = at - 1 + s.mb.stride*toInt(y&1 == 0)
	default:
		*last = (y-2+toInt(y&1 == 0))*s.mb.stride + s.mb.width - 1
	}
	return true
}

// count adds the current macroblock to the statistics.
func (h *coder[P]) count() {
	mb, stat := &h.mb, &h.stat
	stat.macroblocks[mb.kind]++
	intra, skip := mb.kind.intra(), mb.kind.skip()
	report := h.param.LogLevel >= LogInfo
	if (report || h.param.Rate.WriteStatistics) && !intra && !skip && mb.kind != typeBDirect {
		if mb.partition != part8x8 {
			stat.partitions[mb.partition] += 4
		} else {
			for _, part := range mb.subPartitions {
				stat.partitions[part]++
			}
		}
		if h.param.References > 1 {
			for list := range 1 + toInt(h.header.kind == sliceB) {
				for i := range 4 {
					if r := mb.cache.reference[list][cacheIndex[4*i]]; r >= 0 {
						stat.references[list][r]++
					}
				}
			}
		}
	}
	if report {
		h.countDetails(intra, skip)
	}
}

// countDetails adds the patterns and the modes of the current macroblock to the statistics.
//
// Parameters:
//   - intra, skip: the class of the macroblock.
func (h *coder[P]) countDetails(intra, skip bool) {
	mb, stat := &h.mb, &h.stat
	inter := toInt(!intra)
	if h.sps.chroma == chroma444 {
		for i := range 4 {
			for plane := range pick(mb.lumaPattern>>i&1 != 0, 3, 0) {
				at := cacheIndex[4*i+16*plane]
				n := &mb.cache.nonzero
				stat.patterns[inter+2*plane] += toInt(n[at]|n[at+1]|n[at+8]|n[at+9] != 0)
			}
		}
	} else {
		stat.patterns[inter] += bits.OnesCount(uint(mb.lumaPattern))
		stat.patterns[inter+2] += toInt(mb.chromaPattern != 0)
		stat.patterns[inter+4] += mb.chromaPattern >> 1
	}
	if mb.lumaPattern != 0 && !intra {
		stat.transform8x8[0]++
		stat.transform8x8[1] += toInt(mb.largeTransform)
	}
	if intra && mb.kind != typeIPCM {
		switch mb.kind {
		case typeI16x16:
			stat.modes[0][mb.mode16]++
		case typeI8x8:
			for i := 0; i < 16; i += 4 {
				stat.modes[1][mb.cache.modes[cacheIndex[i]]]++
			}
		default:
			for i := range 16 {
				stat.modes[2][mb.cache.modes[cacheIndex[i]]]++
			}
		}
		stat.modes[3][codedChromaMode[mb.chromaMode]]++
	}
	stat.fields[pick(intra, 0, pick(skip, 2, 1))] += toInt(mb.interlaced)
}

// keepMarks keeps the states of the entropy coder that the limits of the slice can need.
//
// Parameters:
//   - at: the index of the macroblock.
//   - firstOfPair: this is not the lower macroblock of a pair.
func (s *sliceWriter[P]) keepMarks(at int, firstOfPair bool) {
	if s.overflow {
		s.mark(&s.code, false)
	}
	if s.mostBits != 0 && firstOfPair {
		s.mark(&s.size, false)
		if s.endOfPart+1-at == s.param.SliceMinMacroblocks {
			s.mark(&s.minimum, false)
		}
	}
}

// run encodes the macroblocks of the slice.
func (s *sliceWriter[P]) run() {
	mb, p, mbaff := &s.mb, s.param, s.header.mbaff
	pair := toInt(mbaff)
	x, y := s.header.first%mb.width, s.header.first/mb.width
	for {
		at, start := y*mb.width+x, s.position()
		firstOfPair := y&pair == 0
		if x == 0 {
			if firstOfPair && p.Rate.BufferSize != 0 {
				s.mark(&s.row, true)
			}
			if !mb.reencode {
				s.filterRow(y, 0)
			}
		}
		s.keepMarks(at, firstOfPair)
		if p.Interlaced {
			s.selectFields(x, y)
		}
		s.loadMacroblock(x, y)
		s.decideMacroblock()
		s.encode(at, y)
		size := s.position() - start
		if s.mostBits != 0 && (!mbaff || !firstOfPair) && s.checkSize(at, x, y) {
			return
		}
		mb.reencode = false
		s.saveMacroblock()
		if !s.countMacroblock(size) {
			// The row has too many bits. Encode it again with a larger quantizer.
			s.restore(&s.row, true)
			mb.reencode = true
			x, y = 0, y-pair
			mb.previous = y*mb.stride - 1
			s.header.last = s.planned
			continue
		}
		s.count()
		if s.deblock {
			s.findMacroblockStrengths()
		}
		if at == s.header.last {
			return
		}
		if mbaff {
			x += y & 1
			y ^= toInt(x < mb.width)
		} else {
			x++
		}
		if x == mb.width {
			x, y = 0, y+1
		}
	}
}

// writeSlice encodes and writes one slice.
func (h *coder[P]) writeSlice() {
	s := &h.slice
	*s = sliceWriter[P]{coder: h}
	s.start()
	s.run()
	if h.header.last < h.header.first {
		return
	}
	w := &h.units
	w.current.LastMacroblock = h.header.last
	if h.param.CABAC {
		h.cabac.flush(h.frameIndex)
		w.Append(h.cabac.data)
	} else {
		if s.skips > 0 {
			w.unsigned(s.skips)
		}
		w.trail()
	}
	w.end()
	if h.header.last == s.endOfPart {
		h.completeThread()
	}
}

// completeThread filters the last rows after the last slice of a thread.
func (h *coder[P]) completeThread() {
	h.stat.otherBits = h.units.Len() + len(h.units.list)*unitOverhead*8 - h.stat.textureBits - h.stat.vectorBits
	h.filterRow(h.sliceEnd, 0)
	if !h.param.SlicedThreads {
		return
	}
	h.broadcastPass(1) // The first thread can continue now.
	for y := h.sliceStart; y <= h.sliceEnd; y++ {
		h.filterRow(y, 1)
	}
	h.broadcastPass(2)
	if h.index > 0 {
		// The first row needs the last row of the slice above.
		h.shared.threads[h.index-1].waitPass(2)
		h.filterRow(h.sliceStart+1<<toInt(h.header.mbaff), 2)
	}
}

// writeSlices encodes and writes all slices of a thread.
func (h *coder[P]) writeSlices() {
	p, s, mb := h.param, &h.header, &h.mb
	last, pair, number := s.last, toInt(s.mbaff), 0
	h.stat = frameStatistics{}
	mb.reencode = false
	for s.first+pair*mb.stride <= last {
		s.last = last
		if number == 0 || h.newSlice(h.output) {
			switch {
			case p.SliceMaxMacroblocks != 0:
				s.last = h.limitSlice(last)
				number++
			case p.Slices != 0 && !p.SlicedThreads:
				number++
				interlaced := toInt(p.Interlaced)
				s.last = h.partStart(number, p.Slices)>>interlaced*(mb.width<<interlaced) - 1
			}
		}
		s.last = min(s.last, last)
		h.writeSlice()
		s.first = s.last + 1
		if pair != 0 && s.first%mb.width != 0 {
			s.first -= mb.stride // The next macroblock is the upper macroblock of the next pair.
		}
	}
}

// limitSlice returns the last macroblock of a slice with the largest permitted number of macroblocks.
//
// Parameters:
//   - last: the last macroblock of the thread.
func (h *coder[P]) limitSlice(last int) int {
	p, first, width := h.param, h.header.first, h.mb.width
	if h.header.mbaff {
		end := 2*(first%width) + first/width*width + p.SliceMaxMacroblocks - 1
		return end%(2*width)/2 + h.mb.stride*(end/(2*width)*2+1)
	}
	end := first + p.SliceMaxMacroblocks - 1
	if end < last && last-end < p.SliceMinMacroblocks {
		end = last - p.SliceMinMacroblocks
	}
	return end
}

// partStart returns the first row of macroblocks of a part of the picture.
//
// Parameters:
//   - index: the number of the part.
//   - count: the number of parts.
func (h *coder[P]) partStart(index, count int) int {
	bias, interlaced := h.param.Slices/2, toInt(h.param.Interlaced)
	if h.param.AVCIntraClass != 0 {
		bias = 0
	}
	return (h.mb.height>>interlaced*index + bias) / count << interlaced
}
