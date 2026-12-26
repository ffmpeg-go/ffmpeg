// Bonk audio decoder
// Copyright (c) 2022 Paul B Mahol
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

// Ported to Go from libavcodec/bonk.c in FFmpeg 9.1.

package lossless

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	bonkHeader    = 17   // The size of the header.
	bonkTaps      = 2048 // The maximum number of coefficients.
	bonkFraction  = 10   // The number of fraction bits of a coefficient.
	bonkScale     = 4    // The number of fraction bits of a sample in the mode that is not lossless.
	bonkLimit     = 1 << (bonkScale + 16)
	bonkFirstStep = 256 // The first expected length of a run, with 8 fraction bits.
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "bonk", LongName: "Bonk audio", New: newBonk})
}

// bonk is the decoder for Bonk. A frame has the coefficients of a lattice filter and the residual of each channel. The bit planes
// of these numbers are compressed with adaptive run lengths.
type bonk struct {
	audiodec.Base
	reservoir  audiodec.Reservoir
	remaining  uint64 // The number of samples for each channel that the file still has.
	isLossless bool
	hasMidSide bool
	perChannel int // The number of residual values for each channel.
	interval   int // The number of samples for each residual value.
	taps       []int32
	residual   []int32
	runs       []bonkRun
	states     [2][]int32 // The state of the filter of each channel. The first value is the newest.
	samples    [2][]int32
	quantizers [bonkTaps]int32 // The scale of the coefficients.
}

// bonkRun is a number of equal bits.
type bonkRun struct {
	isOne bool
	count uint32
}

// newBonk creates a decoder for Bonk.
//
// Parameters:
//   - stream: the format of the stream.
func newBonk(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	header, channels := stream.Extradata, stream.Layout.Channels
	if len(header) < bonkHeader || header[0] != 0 {
		return nil, audiodec.ErrHeader
	}
	if channels < 1 || channels > 2 {
		return nil, audiodec.ErrChannels
	}
	d := &bonk{
		Base:       audiodec.NewBase(stream, avutil.SampleS16Planar),
		remaining:  uint64(binary.LittleEndian.Uint32(header[1:])) / uint64(channels),
		isLossless: header[10] != 0,
		hasMidSide: header[11] != 0,
		taps:       make([]int32, binary.LittleEndian.Uint16(header[12:])),
		interval:   int(header[14]),
		perChannel: int(binary.LittleEndian.Uint16(header[15:])),
	}
	if d.remaining == 0 {
		d.remaining = math.MaxUint64 // The number is not known.
	}
	samples := d.perChannel * d.interval
	d.reservoir.Size = samples * channels * 16
	if len(d.taps) == 0 || len(d.taps) > bonkTaps || samples < len(d.taps) || d.reservoir.Size > (math.MaxInt32-64)/8 {
		return nil, audiodec.ErrHeader
	}
	d.residual = make([]int32, d.perChannel)
	for i := range channels {
		d.states[i], d.samples[i] = make([]int32, len(d.taps)), make([]int32, samples)
	}
	for i := range 512 {
		d.quantizers[i] = int32(math.Sqrt(float64(i + 1)))
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *bonk) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.reservoir.Decode(&d.Base, packet, emit, func(data []byte, start int) (int, error) {
		if d.remaining == 0 {
			return 8 * len(data), nil
		}
		r := bitio.NewLittleReader(data)
		r.Skip(start)
		err := d.frame(&r)
		return r.Position(), err
	})
}

// frame decodes a frame.
//
// Parameters:
//   - r: the data.
func (d *bonk) frame(r *bitio.LittleReader) error {
	if !d.readList(r, d.taps, 0) {
		return audiodec.ErrPacket
	}
	for i := range d.taps {
		d.taps[i] *= d.quantizers[i]
	}
	step := int32(1)
	if !d.isLossless {
		step = int32(r.Bits(16)) << bonkScale
	}
	channels := d.Channels()
	for i := range channels {
		state, samples := d.states[i], d.samples[i]
		latticeState(d.taps, state)
		if !d.readList(r, d.residual, int(r.Bits(4))) {
			return audiodec.ErrPacket
		}
		for j := range samples {
			residual := int32(0)
			if j%d.interval == d.interval-1 {
				residual = d.residual[j/d.interval] * step
			}
			samples[j] = latticeFilter(d.taps, state, residual)
		}
		for j := range state {
			state[j] = samples[len(samples)-1-j]
		}
	}
	count := int(min(uint64(len(d.samples[0])), d.remaining))
	if d.hasMidSide && channels == 2 {
		left, right := d.samples[0][:count], d.samples[1][:count]
		for i, v := range left {
			right[i] += (v + 1) >> 1
			left[i] = v - right[i]
		}
	}
	d.remaining -= uint64(count)
	for i, dst := range audiodec.Planes[int16](d.NewFrame(count)) {
		for j, v := range d.samples[i][:count] {
			if !d.isLossless {
				v = (v + 1<<(bonkScale-1)) >> bonkScale
			}
			dst[j] = int16(min(max(v, math.MinInt16), math.MaxInt16))
		}
	}
	return nil
}

// bonkBelow reads a number that is not larger than a limit. It uses no more bits than necessary.
//
// Parameters:
//   - r: the data.
//   - limit: the largest number.
func bonkBelow(r *bitio.LittleReader, limit uint32) (value uint32) {
	for bit := uint32(1); limit != 0 && bit <= limit-value; bit <<= 1 {
		if r.Flag() {
			value += bit
		}
	}
	return value
}

// readRuns reads the runs of equal bits for the bit planes of a list. The expected length of a run changes with each code. The
// result is false if the data is incorrect.
//
// Parameters:
//   - r: the data.
//   - size: the number of values in the list. The runs end when each value had a zero.
func (d *bonk) readRuns(r *bitio.LittleReader, size int) bool {
	d.runs = d.runs[:0]
	step, isOne := int32(bonkFirstStep), false
	for zeros := 0; zeros < size; {
		if r.Left() <= 0 {
			return false
		}
		length := uint32(step >> 8)
		if !r.Flag() {
			// The run is longer than expected.
			if length > 0 {
				d.runs = append(d.runs, bonkRun{isOne, length})
			}
			if !isOne {
				zeros += int(length)
			}
			if step > math.MaxInt32/9*8+1 {
				return false
			}
			step += step / 8
		} else if length > 0 {
			// The run ends here, and one bit with the other value follows it.
			run := bonkBelow(r, length-1)
			if run > 0 {
				d.runs = append(d.runs, bonkRun{isOne, run})
			}
			d.runs = append(d.runs, bonkRun{!isOne, 1})
			if isOne {
				zeros++
			} else {
				zeros += int(run)
			}
			step -= step / 8
		}
		if step < bonkFirstStep {
			step = 65536 / step
			isOne = !isOne
		}
	}
	return true
}

// readList reads a list of numbers. The result is false if the data is incorrect.
//
// Parameters:
//   - r: the data.
//   - list: the function fills it.
//   - lowBits: the number of low bits that are not compressed.
func (d *bonk) readList(r *bitio.LittleReader, list []int32, lowBits int) bool {
	for i := range list {
		list[i] = int32(r.Bits(lowBits))
	}
	if !d.readRuns(r, len(list)) {
		return false
	}
	// Each bit increases a number by one step, or it is the end of that number. If the remaining numbers all have the same bit in
	// some planes, those planes are done together.
	runs, level, passes := d.runs, int32(0), int32(1)
	for i, zeros := 0, 0; zeros < len(list); i++ {
		if len(runs) == 0 {
			return false
		}
		run := &runs[0]
		if i == len(list) {
			i = 0
			level += passes << lowBits
			passes = 1
			if rest := uint32(len(list) - zeros); run.isOne && run.count > rest {
				passes = int32(run.count / rest)
			}
		}
		if level > 1<<16 {
			return false
		}
		if list[i] < level {
			continue
		}
		if run.isOne {
			list[i] += passes << lowBits
		} else {
			zeros++
		}
		if run.count -= uint32(passes); run.count == 0 {
			runs = runs[1:]
		}
	}
	for i, v := range list {
		if v != 0 && r.Flag() {
			list[i] = -v
		}
	}
	return true
}

// latticeShift removes the fraction bits of a product. The result for a negative number is one more than the usual result.
//
// Parameters:
//   - v: the product.
func latticeShift(v int32) int32 { return v>>bonkFraction - v>>31 }

// latticeFilter calculates the next sample of a lattice filter and updates the state.
//
// Parameters:
//   - taps: the coefficients.
//   - state: the state of the filter, with the same length.
//   - residual: the input of the filter.
func latticeFilter(taps, state []int32, residual int32) int32 {
	last := len(taps) - 1
	state = state[:last+1]
	v := residual - latticeShift(taps[last]*state[last])
	for i := last - 1; i >= 0; i-- {
		tap, s := taps[i], state[i]
		v -= latticeShift(tap * s)
		state[i+1] = s + latticeShift(tap*v)
	}
	v = min(max(v, -bonkLimit), bonkLimit)
	state[0] = v
	return v
}

// latticeState calculates the state of a lattice filter from the last samples.
//
// Parameters:
//   - taps: the coefficients.
//   - state: the last samples, with the newest first. The function changes it to the state.
func latticeState(taps, state []int32) {
	for i := len(taps) - 2; i >= 0; i-- {
		v, rest := state[i], state[i+1:]
		for j, tap := range taps[:len(rest)] {
			s := rest[j]
			rest[j] = s + latticeShift(tap*v)
			v += latticeShift(tap * s)
		}
	}
}
