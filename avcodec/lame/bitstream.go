// LAME, bit reservoir and bitstream
// Copyright (c) 1999-2000 Mark Taylor
// Copyright (c) 1999-2002 Takehiro Tominaga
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

// Ported to Go from libmp3lame/bitstream.c and libmp3lame/reservoir.c in LAME 3.100.

package lame

import (
	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// reservoir counts the bits that the frames before the current one did not use. The current frame can use them.
type reservoir struct {
	size  int // The number of bits in the reservoir.
	limit int // The largest number of bits.

	rateIndex   int  // The number of the bit rate of the frame in the header.
	padding     bool // The frame has one more byte.
	start       int  // The number of bytes between the first byte of the data and the frame.
	drainBefore int  // The number of unused bits before the data.
	drainAfter  int  // The number of unused bits after the data.
}

// currentBits returns the number of bits of the frame with its bit rate. It is getframebits in LAME.
func (q *quantizer) currentBits() int { return q.frameBits(q.rates[q.rateIndex], q.padding) }

// startFrame calculates the mean number of bits of a granule, and the largest number of bits of the frame. It is ResvFrameBegin in
// LAME.
func (q *quantizer) startFrame() (mean, largest int) {
	size := q.currentBits()
	mean = (size - q.sideSize*8) / q.granules
	q.limit = 0
	if q.useReservoir {
		q.limit = max(min(q.bufferLimit-size, 8*256*q.granules-8), 0)
	}
	q.drainBefore = 0
	return mean, min(mean*q.granules+min(q.size, q.limit), q.bufferLimit)
}

// availableBits calculates the number of bits for a granule, and the number of bits that the reservoir can add to it. It is
// ResvMaxBits in LAME.
//
// Parameters:
//   - mean: the mean number of bits of a granule.
//   - second: true for the second granule with a constant bit rate. The reservoir does not have the bits of the first granule yet.
func (q *quantizer) availableBits(mean int, second bool) (target, extra int) {
	size := q.size
	if second {
		size += mean
	}
	target = mean
	full := 0 // The number of bits that the granule must use because the reservoir is almost full.
	if size*10 > q.limit*9 {
		full = size - q.limit*9/10
		target += full
	} else if q.useReservoir {
		target = int(float64(target) - float64(.1*float64(mean)))
	}
	return target, max(min(size, q.limit*6/10)-full, 0)
}

// remove takes the bits of a granule from the reservoir. It is ResvAdjust in LAME.
//
// Parameters:
//   - g: the granule.
func (q *quantizer) remove(g *granule) { q.size -= g.bits + g.scaleBits }

// endFrame adds the bits of the frame to the reservoir. If it is too full, there are unused bits in the frame. It is ResvFrameEnd in
// LAME.
//
// Parameters:
//   - mean: the mean number of bits of a granule.
func (q *quantizer) endFrame(mean int) {
	q.size += mean * q.granules
	unused := q.size % 8
	unused += max(q.size-unused-q.limit, 0)

	// The bits can be before the data if the data starts before the frame.
	before := min(q.start*8, unused) / 8
	q.drainBefore = 8 * before
	q.start -= before
	q.drainAfter = unused - 8*before
	q.size -= unused
}

// pendingHeader is a header with its side information. The frames before it can have more data than their size permits. Thus the
// encoder puts the header into the stream later.
type pendingHeader struct {
	at   int // The position in the stream in bits.
	data []byte
}

// bitstream collects the bytes of the output.
type bitstream struct {
	*settings
	data    []byte // The bytes that are ready.
	total   int    // The number of bits of these bytes, and of all bytes before them.
	bits    uint64 // The bits that are not a full byte yet.
	count   int    // Their number.
	headers []pendingHeader
	next    int    // The position of the next header in bits.
	filler  uint32 // The value of the next unused bit.
}

// put writes a number.
//
// Parameters:
//   - v: the number.
//   - n: the number of bits, which is 32 or less.
func (b *bitstream) put(v uint32, n int) {
	b.bits = b.bits<<n | uint64(v)
	for b.count += n; b.count >= 8; b.total += 8 {
		if len(b.headers) > 0 && b.headers[0].at == b.total {
			b.data = append(b.data, b.headers[0].data...)
			b.total += 8 * len(b.headers[0].data)
			b.headers = b.headers[1:]
		}
		b.count -= 8
		b.data = append(b.data, byte(b.bits>>b.count))
	}
}

// fill writes bits that a decoder ignores. The first bytes are the name of the encoder. It is drain_into_ancillary in LAME.
//
// Parameters:
//   - n: the number of bits.
func (b *bitstream) fill(n int) {
	const name, version = "LAME", "3.100"
	for i := 0; i < len(name) && n >= 8; i++ {
		b.put(uint32(name[i]), 8)
		n -= 8
	}
	if n >= 32 {
		for i := 0; i < len(version) && n >= 8; i++ {
			b.put(uint32(version[i]), 8)
			n -= 8
		}
	}
	for ; n > 0; n-- {
		b.put(b.filler, 1)
		if b.useReservoir {
			b.filler ^= 1
		}
	}
}

// addHeader puts the header and the side information of a frame in the list of headers. It is encodeSideInfo2 in LAME.
//
// Parameters:
//   - q: the quantizer, which has the frame.
//   - midSide: true if the channels are mid and side.
func (b *bitstream) addHeader(q *quantizer, midSide bool) {
	h := b.header
	h.BitRateIndex, h.Padding = q.rateIndex, q.padding
	if midSide {
		h.ModeExtension = mpegaudio.MidSideStereo
	}
	w := bitio.NewWriter(make([]byte, 0, b.sideSize))
	w.Bits(32, h.Encode())
	low := btoi(b.version == 0)
	w.Bits(9-low, uint32(q.start))
	if low != 0 {
		w.Bits(b.channels, 0) // Private bits.
	} else {
		w.Bits(7-2*b.channels, 0)
		for i := range b.channels {
			for _, v := range q.shared[i] {
				w.Flag(v)
			}
		}
	}
	for i := range b.granules {
		for j := range b.channels {
			q.parts[i][j].writeSide(&w, low != 0)
		}
	}
	b.headers = append(b.headers, pendingHeader{b.next, w.Bytes()})
	b.next += q.currentBits()
}

// writeSide writes the side information.
//
// Parameters:
//   - w: the writer for the side information.
//   - low: true for a low sample rate.
func (g *granule) writeSide(w *bitio.Writer, low bool) {
	w.Bits(12, uint32(g.bits+g.scaleBits))
	w.Bits(9, uint32(g.pairs/2))
	w.Bits(8, uint32(g.gain))
	w.Bits(4+5*btoi(low), uint32(g.compression))
	w.Flag(g.blockType != blockNormal)
	if g.blockType != blockNormal {
		w.Bits(2, uint32(g.blockType))
		w.Flag(false) // There are no blocks with long and short parts.
		w.Bits(5, uint32(g.tables[0]))
		w.Bits(5, uint32(g.tables[1]))
		for _, v := range g.partGains[:3] {
			w.Bits(3, uint32(v))
		}
	} else {
		for _, v := range g.tables {
			w.Bits(5, uint32(v))
		}
		w.Bits(4, uint32(g.counts[0]))
		w.Bits(3, uint32(g.counts[1]))
	}
	if !low {
		w.Flag(g.emphasis)
	}
	w.Bits(1, uint32(g.coarse))
	w.Bits(1, uint32(g.onesTable))
}

// writeScales writes the scale factors.
//
// Parameters:
//   - g: the granule.
func (b *bitstream) writeScales(g *granule) {
	if b.version == 0 {
		at := 0
		for i, count := range g.partition {
			for _, v := range g.scales[at:][:count] {
				b.put(uint32(max(v, 0)), g.sizes[i])
			}
			at += int(count)
		}
		return
	}
	for i, v := range g.scales[:g.scaleCount] {
		if v != scaleCopied {
			b.put(uint32(v), int(mpegaudio.ScaleSizes[btoi(i >= g.firstScales)][g.compression]))
		}
	}
}

// writeValues writes the values of a granule.
//
// Parameters:
//   - g: the granule.
func (b *bitstream) writeValues(g *granule) {
	var ends [3]int
	if g.blockType == blockShort {
		ends = [3]int{3 * b.short[3], g.pairs, g.pairs}
	} else {
		ends = [3]int{b.long[g.counts[0]+1], b.long[g.counts[0]+g.counts[1]+2], g.pairs}
	}
	start := 0
	for i, end := range ends {
		end = min(end, g.pairs)
		b.writePairs(g, start, end, &pairCodes[g.tables[i]])
		start = max(start, end)
	}

	code := &quadCodes[g.onesTable]
	for i := g.pairs; i < g.ones; i += 4 {
		symbol := quadIndex(g.values[i:][:4])
		bits, n := code.codes[symbol], int(code.lengths[symbol])
		for j, v := range g.values[i:][:4] {
			if v != 0 {
				bits, n = bits<<1|uint32(btoi(g.spectrum[i+j] < 0)), n+1
			}
		}
		b.put(bits, n)
	}
}

// writePairs writes the pairs of values of a region. It is Huffmancode in LAME.
//
// Parameters:
//   - g: the granule.
//   - start, end: the lines of the region.
//   - code: the Huffman table.
func (b *bitstream) writePairs(g *granule, start, end int, code *pairCode) {
	if code == &pairCodes[0] {
		return
	}
	for i := start; i < end; i += 2 {
		pair := g.values[i:][:2]
		symbol := min(pair[0], smallPair)<<4 | min(pair[1], smallPair)
		b.put(code.codes[symbol], int(code.lengths[symbol]))
		for j, v := range pair {
			if v >= smallPair && code.extra > 0 {
				b.put(uint32(v-smallPair), code.extra)
			}
			if v != 0 {
				b.put(uint32(btoi(g.spectrum[i+j] < 0)), 1)
			}
		}
	}
}

// writeFrame writes a frame. It is format_bitstream in LAME.
//
// Parameters:
//   - q, midSide: refer to addHeader.
func (b *bitstream) writeFrame(q *quantizer, midSide bool) {
	b.fill(q.drainBefore)
	b.addHeader(q, midSide)
	used := 8*b.sideSize + q.drainAfter
	for i := range b.granules {
		for j := range b.channels {
			g := &q.parts[i][j]
			b.writeScales(g)
			b.writeValues(g)
			used += g.bits + g.scaleBits
		}
	}
	b.fill(q.drainAfter)
	q.start += (q.currentBits() - used) / 8
}

// flush fills all frames, such that the stream has all headers. It is flush_bitstream in LAME.
func (b *bitstream) flush() {
	unused := b.next - b.total
	for _, h := range b.headers {
		unused -= 8 * len(h.data)
	}
	b.fill(unused)
}
