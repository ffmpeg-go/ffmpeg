// The arithmetic coder of the x264 encoder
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

// Ported to Go from common/cabac.c and common/cabac.h in x264 core 165, commit b35605ac.

package x264

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/h264tables"
)

// contextCount has the number of contexts that a stream without the format 4:4:4 uses.
const contextCount = 460

// contextStates has the states at the start of a slice.
type contextStates = [1024]uint8

// arithmeticCoder writes symbols with the arithmetic code of the standard (CABAC). It can also only count the bits.
type arithmeticCoder struct {
	counting    bool // The coder writes no data.
	size        int  // The number of bits that the coder counted, with 8 bits for the fraction.
	low         int
	width       int // The range of the interval.
	queue       int // The number of bits in low, minus 8.
	outstanding int // The number of bytes 0xFF that wait for a carry.
	data        []byte
	states      contextStates
}

// contextStart calculates the states at the start of a slice.
//
// Parameters:
//   - table: zero for a slice without motion, or cabac_init_idc plus one.
//   - quantizer: the quantizer of the slice, in units of the standard.
func contextStart(table, quantizer int) (states contextStates) {
	for i, start := range &h264tables.ContextStart[table] {
		state := min(max(int(start[0])*quantizer>>4+int(start[1]), 1), 126)
		states[i] = uint8(min(state, 127-state)<<1 | state>>6)
	}
	return states
}

// start prepares the interval for new data.
func (a *arithmeticCoder) start() {
	a.low, a.width, a.outstanding = 0, 0x1FE, 0
	a.queue = -9 // The coder shifts the first bit away and does not write it.
}

// position returns the number of bits that the coder wrote.
func (a *arithmeticCoder) position() int { return (len(a.data)+a.outstanding)*8 + a.queue }

// output writes a byte if the queue is full.
func (a *arithmeticCoder) output() {
	if a.queue < 0 {
		return
	}
	v := a.low >> (a.queue + 10)
	a.low &= 0x400<<a.queue - 1
	a.queue -= 8
	if v&0xFF == 0xFF {
		a.outstanding++
		return
	}
	carry := v >> 8
	if carry != 0 {
		// The byte before is not 0xFF, thus the carry stops there.
		a.data[len(a.data)-1]++
	}
	for ; a.outstanding > 0; a.outstanding-- {
		a.data = append(a.data, uint8(carry-1))
	}
	a.data = append(a.data, uint8(v))
}

// shift makes the interval large enough for the next symbol.
func (a *arithmeticCoder) shift() {
	n := renormShifts[a.width>>3]
	a.width <<= n
	a.low <<= n
	a.queue += int(n)
	a.output()
}

// decide codes a symbol and changes the state of its context.
//
// Parameters:
//   - context: the context.
//   - bit: the symbol.
func (a *arithmeticCoder) decide(context, bit int) {
	state := &a.states[context&1023]
	if a.counting {
		a.size += int(symbolCosts[(*state^uint8(bit))&127])
		*state = nextStates[*state&127][bit&1]
		return
	}
	a.write(state, bit)
}

// decideOnce codes a symbol with a context that the macroblock does not use again. If the coder only counts the bits, it does
// not change the state.
//
// Parameters:
//   - context: the context.
//   - bit: the symbol.
func (a *arithmeticCoder) decideOnce(context, bit int) {
	state := &a.states[context&1023]
	if a.counting {
		a.size += int(symbolCosts[(*state^uint8(bit))&127])
		return
	}
	a.write(state, bit)
}

// write writes a symbol.
//
// Parameters:
//   - state: the state of the context.
//   - bit: the symbol.
func (a *arithmeticCoder) write(state *uint8, bit int) {
	s := *state & 127
	lower := int(lowerRanges[s>>1][(a.width>>6)&3])
	a.width -= lower
	if bit != int(s&1) {
		a.low += a.width
		a.width = lower
	}
	*state = nextStates[s][bit&1]
	a.shift()
}

// bypass codes a symbol with equal probabilities.
//
// Parameters:
//   - bit: the symbol.
func (a *arithmeticCoder) bypass(bit int) {
	if a.counting {
		a.size += 256
		return
	}
	a.low = a.low<<1 + -bit&a.width
	a.queue++
	a.output()
}

// exponential codes a number with an exponential Golomb code. All symbols have equal probabilities.
//
// Parameters:
//   - order: the number of bits of the smallest code.
//   - v: the number.
func (a *arithmeticCoder) exponential(order, v int) {
	v += 1 << order
	size := bits.Len(uint(v)) - 1
	if a.counting {
		a.size += (2*size + 1 - order) << 8
		return
	}
	// The code has a one for each additional bit, a zero, and the bits.
	extra := size - order
	code := ((1<<extra-1)<<1)<<size | v&(1<<size-1)
	count := 2*size + 1 - order
	for n := (count-1)&7 + 1; count > 0; n = 8 {
		count -= n
		a.low = a.low<<n + (code>>count&0xFF)*a.width
		a.queue += n
		a.output()
	}
}

// ones codes a sequence of symbols with the value one.
//
// Parameters:
//   - context: the context of all symbols.
//   - count: the number of symbols, from 0 to 13.
//   - stop: codes a zero after the ones.
func (a *arithmeticCoder) ones(context, count int, stop bool) {
	if a.counting {
		run := &unaryRuns[toInt(stop)][count]
		state := &a.states[context&1023]
		a.size += int(run.costs[*state&127])
		*state = run.states[*state&127]
		return
	}
	state := &a.states[context&1023]
	for range count {
		a.write(state, 1)
	}
	if stop {
		a.write(state, 0)
	}
}

// unaryRun has the cost of a sequence of symbols and the state after it, for each state before it.
type unaryRun struct {
	costs  [128]uint16
	states [128]uint8
}

// newUnaryRun calculates the costs of a sequence of ones.
//
// Parameters:
//   - count: the number of ones.
//   - stop: the sequence has a zero at the end.
//   - bypass: the number of symbols with equal probabilities after the sequence.
func newUnaryRun(count int, stop bool, bypass int) (run unaryRun) {
	for start := range run.states {
		a := arithmeticCoder{counting: true, size: bypass << 8}
		a.states[0] = uint8(start)
		for range count {
			a.decide(0, 1)
		}
		if stop {
			a.decide(0, 0)
		}
		run.costs[start], run.states[start] = uint16(a.size), a.states[0]
	}
	return run
}

// unaryRuns has the sequences for [arithmeticCoder.ones]. The first index is 1 if the sequence has a zero at the end.
var unaryRuns = func() (runs [2][14]unaryRun) {
	for count := range 14 {
		runs[0][count], runs[1][count] = newUnaryRun(count, false, 0), newUnaryRun(count, true, 0)
	}
	return runs
}()

// levelRuns has the sequences for a level and its sign. The index is the level minus one, with a maximum of 14.
var levelRuns = func() (runs [15]unaryRun) {
	for i := range runs {
		runs[i] = newUnaryRun(max(i-1, 0), i > 0 && i < 14, 1)
	}
	return runs
}()

// terminal codes that this is not the end of the slice.
func (a *arithmeticCoder) terminal() {
	if a.counting {
		a.size += 7
		return
	}
	a.width -= 2
	a.shift()
}

// flush codes the end of the slice and writes all bits.
//
// Parameters:
//   - picture: the number of the picture. It selects the value of a bit that decoders ignore.
func (a *arithmeticCoder) flush(picture int) {
	a.low += a.width - 2
	a.low = (a.low | 1) << 9
	a.queue += 9
	a.output()
	a.output()
	a.low <<= -a.queue
	a.low |= 0x35A4E4F5 >> (picture & 31) & 1 << 10
	a.queue = 0
	a.output()
	for ; a.outstanding > 0; a.outstanding-- {
		a.data = append(a.data, 0xFF)
	}
}
