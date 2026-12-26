// WavPack lossless audio decoder
// Copyright (c) 2006,2011 Konstantin Shishkov
// Copyright (c) 2020 David Bryant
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

// Ported to Go from libavcodec/wavpack.c in FFmpeg 9.1.

package wavpack

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/dsd"
)

// These are the types of the codes for Direct Stream Digital audio.
const (
	dsdRaw  = 0
	dsdFast = 1 // The probability of a byte depends on the previous byte of the channel.
	dsdHigh = 3 // The probability of a bit comes from a filter.
)

// dsdReader reads the bytes of Direct Stream Digital audio with an arithmetic decoder.
type dsdReader struct {
	data             []byte
	low, high, value uint32
	check            uint32
}

// read reads the bytes of a block. If the check is incorrect, the result is silence.
//
// Parameters:
//   - mode: the type of the codes.
//   - check: the expected check of the bytes.
//   - dst: the function fills the bytes of each channel.
//   - isStereo: false if the data has only one channel.
func (r *dsdReader) read(mode int, check uint32, dst [][]byte, isStereo bool) error {
	coded := dst
	if !isStereo {
		coded = dst[:1]
	}
	r.check = math.MaxUint32
	decode := map[int]func([][]byte) bool{dsdRaw: r.readRaw, dsdFast: r.readFast, dsdHigh: r.readHigh}[mode]
	if !decode(coded) {
		return audiodec.ErrPacket
	}
	if r.check != check {
		for _, channel := range coded {
			for i := range channel {
				channel[i] = dsd.Silence
			}
		}
	}
	if len(dst) > len(coded) {
		copy(dst[1], dst[0])
	}
	return nil
}

// put adds a byte to the check.
//
// Parameters:
//   - v: the byte.
func (r *dsdReader) put(v byte) { r.check = r.check*3 + uint32(v) }

// readRaw reads bytes that have no codes.
//
// Parameters:
//   - dst: the function fills the bytes of each channel.
func (r *dsdReader) readRaw(dst [][]byte) bool {
	if len(r.data) != len(dst)*len(dst[0]) {
		return false
	}
	for i, v := range r.data {
		dst[i%len(dst)][i/len(dst)] = v
		r.put(v)
	}
	return true
}

// start starts the arithmetic decoder.
func (r *dsdReader) start() {
	r.value, r.data = binary.BigEndian.Uint32(r.data), r.data[4:]
	r.low, r.high = 0, math.MaxUint32
}

// isReady tells if the first byte of the interval is known. Then the decoder needs a new byte.
func (r *dsdReader) isReady() bool { return (r.low^r.high)>>24 == 0 }

// refill reads new bytes while the first byte of the interval is known.
func (r *dsdReader) refill() {
	for r.isReady() && len(r.data) > 0 {
		r.value = r.value<<8 | uint32(r.data[0])
		r.high, r.low, r.data = r.high<<8|0xFF, r.low<<8, r.data[1:]
	}
}

// These are the limits for the tables of the type dsdFast.
const (
	mostHistoryBits = 5
	mostEntries     = 1280 // The average size of a list.
)

// history contains the probabilities of the bytes after a group of bytes.
type history struct {
	probabilities [256]uint8
	sums          [256]uint16 // The sum of the probabilities up to each byte.
	values        []uint8     // Each byte is in this list as many times as its probability.
}

// readFast reads the type dsdFast.
//
// Parameters:
//   - dst: refer to [dsdReader.readRaw].
func (r *dsdReader) readFast(dst [][]byte) bool {
	if len(r.data) < 2 || r.data[0] > mostHistoryBits {
		return false
	}
	list := make([]history, 1<<r.data[0])
	if !r.readProbabilities(list) || len(r.data) < 4 {
		return false
	}
	r.start()
	mask := byte(len(list) - 1)
	var last [2]byte // The previous byte of each channel.
	for i := range dst[0] {
		for ch := range dst {
			h := &list[last[ch]&mask]
			total := uint32(h.sums[255])
			if total == 0 {
				return false
			}
			unit := (r.high - r.low) / total
			if unit == 0 {
				if len(r.data) >= 4 {
					r.start()
				}
				r.low, r.high = 0, math.MaxUint32
				unit = r.high / total
			}
			index := (r.value - r.low) / unit
			if index >= total {
				return false
			}
			code := h.values[index]
			if code > 0 {
				r.low += uint32(h.sums[code-1]) * unit
			}
			r.high = r.low + uint32(h.probabilities[code])*unit - 1
			dst[ch][i], last[ch] = code, code
			r.put(code)
			r.refill()
		}
	}
	return true
}

// readProbabilities reads the tables of the type dsdFast.
//
// Parameters:
//   - list: the tables.
func (r *dsdReader) readProbabilities(list []history) bool {
	largest := r.data[1]
	r.data = r.data[2:]
	count := 256 * len(list)
	put := func(i int, v byte) { list[i/256].probabilities[i%256] = v }
	if largest == math.MaxUint8 {
		if len(r.data) <= count {
			return false
		}
		for i, v := range r.data[:count] {
			put(i, v)
		}
		r.data = r.data[count:]
	} else {
		position := 0
		for position < count && len(r.data) > 0 {
			code := r.data[0]
			r.data = r.data[1:]
			if code == 0 {
				break
			}
			if code <= largest {
				put(position, code)
				position++
			} else { // The code is a number of zeros, and the tables are already zero.
				position += int(code - largest)
			}
		}
		if position < count {
			return false
		}
		if len(r.data) > 0 {
			if r.data[0] != 0 {
				return false
			}
			r.data = r.data[1:]
		}
	}
	total := 0
	for i := range list {
		h, sum := &list[i], 0
		for v, p := range h.probabilities {
			sum += int(p)
			h.sums[v] = uint16(sum)
		}
		if total += sum; total > len(list)*mostEntries {
			return false
		}
		h.values = make([]uint8, 0, sum)
		for v, p := range h.probabilities {
			for range p {
				h.values = append(h.values, uint8(v))
			}
		}
	}
	return true
}

// These are the constants of the type dsdHigh.
const (
	probabilityUp   = 0x010000fe
	probabilityDown = 0x00010000
	decay           = 8
	precision       = 20 // The number of fractional bits of the filters.
	indexShift      = precision - 12
	rateStep        = 20
)

// bitFilter predicts the next bit of a channel.
type bitFilter struct {
	value, factor int32
	states        [6]int32
	byte          byte
}

// probabilityTable contains the probability of a one for each result of a filter.
type probabilityTable [256]int32

// newProbabilityTable makes a table.
//
// Parameters:
//   - rate: the size of the first steps.
func newProbabilityTable(rate int) *probabilityTable {
	t := new(probabilityTable)
	value := int32(0x808000)
	move := func(count int) {
		for ; count > 0 && value != probabilityDown; count-- {
			value += (probabilityDown - value) >> decay
		}
	}
	rate <<= 8
	move((rate + 128) >> 8)
	for i := range len(t) / 2 {
		t[i], t[len(t)-1-i] = value, 0x100ffff-value
		if value > probabilityDown {
			rate += (rate*rateStep + 128) >> 8
			move((rate + 64) >> 7)
		}
	}
	return t
}

// readHigh reads the type dsdHigh.
//
// Parameters:
//   - dst: refer to [dsdReader.readRaw].
func (r *dsdReader) readHigh(dst [][]byte) bool {
	const (
		channelSize = 7
		stateBytes  = 5
	)
	if len(r.data) < 6+channelSize*len(dst) || r.data[1] != rateStep {
		return false
	}
	table := newProbabilityTable(int(r.data[0]))
	r.data = r.data[2:]
	var filters [2]bitFilter
	for ch := range dst {
		f := &filters[ch]
		for i, v := range r.data[:stateBytes] {
			f.states[i] = int32(v) << (precision - 8)
		}
		f.factor = int32(int16(binary.LittleEndian.Uint16(r.data[stateBytes:])))
		r.data = r.data[channelSize:]
	}
	r.start()
	for i := range dst[0] {
		for ch := range dst {
			filters[ch].predict()
		}
		for range 8 {
			for ch := range dst {
				f := &filters[ch]
				bit, ok := r.bit(&table[f.value>>indexShift&0xFF])
				if !ok {
					return false
				}
				f.update(bit)
			}
		}
		for ch := range dst {
			f := &filters[ch]
			dst[ch][i] = f.byte
			r.put(f.byte)
			f.factor -= (f.factor + 512) >> 10
		}
	}
	return true
}

// bit reads one bit and changes its probability. The result is -1 for a one, and 0 for a zero.
//
// Parameters:
//   - probability: the probability of a one.
func (r *dsdReader) bit(probability *int32) (bit int32, ok bool) {
	split := r.low + (r.high-r.low)>>8*uint32(*probability>>16)
	if r.value <= split {
		r.high = split
		*probability += (probabilityUp - *probability) >> decay
		bit = -1
	} else {
		r.low = split + 1
		*probability += (probabilityDown - *probability) >> decay
	}
	if r.isReady() && len(r.data) == 0 {
		return 0, false
	}
	r.refill()
	return bit, true
}

// predict calculates the result of the filter.
func (f *bitFilter) predict() {
	f.value = f.states[0] - f.states[4] + (f.states[5]*f.factor)>>2
}

// update changes the filter after a bit.
//
// Parameters:
//   - bit: -1 for a one, and 0 for a zero.
func (f *bitFilter) update(bit int32) {
	s := &f.states
	value := f.value + s[5]*8
	f.byte = f.byte<<1 | byte(bit&1)
	if value^(value-s[5]*16) < 0 { // The bit is near the limit, thus the factor has an effect.
		f.factor += (value^bit)>>31 | 1
	}
	target := bit & (1 << precision)
	s[0] += (target - s[0]) >> 6
	s[1] += (target - s[1]) >> 4
	s[2] += (s[1] - s[2]) >> 4
	s[3] += (s[2] - s[3]) >> 4
	change := (s[3] - s[4]) >> 4
	s[4] += change
	s[5] += (change - s[5]) >> 3
	f.predict()
}
