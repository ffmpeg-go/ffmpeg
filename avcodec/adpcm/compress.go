// Codes of the ADPCM encoders
// Copyright (c) 2001-2003 The FFmpeg project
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

// Ported to Go from libavcodec/adpcmenc.c in FFmpeg 9.1.

package adpcm

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/adpcm"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// encodings contains all encoders.
var encodings = [...]encoding{
	{
		name: "adpcm_argo", longName: "ADPCM Argonaut Games", planar: true,
		setup: func(_ *encoder, p *avcodec.Parameters, channels int) {
			p.FrameSize, p.BlockAlign = argoSamples, 17*channels
		},
		encode: encodeArgo,
	},
	{
		name: "adpcm_ima_alp", longName: "ADPCM IMA High Voltage Software ALP", hasSize: true, smallLast: true,
		setup: halves, encode: codesOnly(true, 2, highFirst, compressWhole, nil),
	},
	{
		name: "adpcm_ima_amv", longName: "ADPCM IMA AMV", hasSize: true, anySize: true, hasSearch: true,
		monoOnly: true, rates: []int{22050},
		setup: func(e *encoder, p *avcodec.Parameters, _ int) {
			p.FrameSize, p.BlockAlign = e.blockSize, 8+(e.blockSize+1)/2
		},
		encode: encodeAMV,
	},
	{
		name: "adpcm_ima_apm", longName: "ADPCM IMA Ubisoft APM", hasSize: true, smallLast: true,
		setup: func(e *encoder, p *avcodec.Parameters, channels int) {
			halves(e, p, channels)
			p.Extradata = make([]byte, 28)
		},
		encode: codesOnly(true, 2, highFirst, compressQT, nil),
	},
	{
		name: "adpcm_ima_qt", longName: "ADPCM IMA QuickTime", planar: true, hasSearch: true,
		setup: func(_ *encoder, p *avcodec.Parameters, channels int) {
			p.FrameSize, p.BlockAlign = 64, 34*channels
		},
		encode: encodeQT,
	},
	{
		name: "adpcm_ima_ssi", longName: "ADPCM IMA Simon & Schuster Interactive", hasSize: true, smallLast: true,
		setup: halves, encode: codesOnly(false, 1, highFirst, compressQT, nil),
	},
	{
		name: "adpcm_ima_wav", longName: "ADPCM IMA WAV", planar: true, hasSize: true, hasSearch: true,
		setup: func(e *encoder, p *avcodec.Parameters, channels int) {
			p.FrameSize, p.BlockAlign = (e.blockSize-4*channels)*8/(4*channels)+1, e.blockSize
			setBitRate(p)
		},
		encode: encodeWAV,
	},
	{
		name: "adpcm_ima_ws", longName: "ADPCM IMA Westwood", hasSize: true, smallLast: true,
		setup: halves, encode: codesOnly(true, 2, lowFirst, compressIMA, nil),
	},
	{
		name: "adpcm_ms", longName: "ADPCM Microsoft", hasSize: true, hasSearch: true,
		setup: func(e *encoder, p *avcodec.Parameters, channels int) {
			p.FrameSize, p.BlockAlign = (e.blockSize-headerMS*channels)*2/channels+2, e.blockSize
			setBitRate(p)
			p.Extradata = binary.LittleEndian.AppendUint16(nil, uint16(p.FrameSize))
			p.Extradata = binary.LittleEndian.AppendUint16(p.Extradata, uint16(len(adpcm.AdaptCoeff1)))
			for i := range adpcm.AdaptCoeff1 {
				p.Extradata = binary.LittleEndian.AppendUint16(p.Extradata, uint16(adpcm.AdaptCoeff1[i]*4))
				p.Extradata = binary.LittleEndian.AppendUint16(p.Extradata, uint16(adpcm.AdaptCoeff2[i]*4))
			}
		},
		encode: encodeMS,
	},
	{
		name: "adpcm_swf", longName: "ADPCM Shockwave Flash", rates: []int{11025, 22050, 44100}, hasSearch: true,
		setup: func(_ *encoder, p *avcodec.Parameters, channels int) {
			p.FrameSize = 4096 // The format permits only this size.
			p.BlockAlign = (2 + channels*(22+4*(p.FrameSize-1)) + 7) / 8
		},
		encode: encodeSWF,
	},
	{
		name: "adpcm_yamaha", longName: "ADPCM Yamaha", hasSize: true, hasSearch: true,
		setup: halves, encode: codesOnly(false, 1, lowFirst, compressYamaha, expandNodeYamaha),
	},
}

// headerMS is the number of bytes for each channel at the start of a packet of the Microsoft codec.
const headerMS = 7

// absolute returns the absolute value of a number and the bit for its sign in a code.
//
// Parameters:
//   - v: the number.
func absolute(v int) (magnitude, sign int) {
	if v < 0 {
		return -v, 8
	}
	return v, 0
}

// difference converts a code to the difference between two samples.
//
// Parameters:
//   - step: the size of the step.
//   - code: the code.
func difference(step int, code uint8) int { return step * int(adpcm.YamahaDifferences[code&15]) / 8 }

// changeIndex returns the position of the step after a code.
//
// Parameters:
//   - index: the present position.
//   - code: the code.
func changeIndex(index int, code uint8) int {
	return min(max(index+int(adpcm.IndexChanges[code&15]), 0), adpcm.LastIndex)
}

// changeYamaha returns the step of the Yamaha codec after a code.
//
// Parameters:
//   - step: the present step.
//   - code: the code.
func changeYamaha(step int, code uint8) int {
	return min(max(step*int(adpcm.YamahaScales[code&15])>>8, 127), 24576)
}

// compressIMA returns the best code for a sample, and changes the state to the state of the decoder.
//
// Parameters:
//   - s: the state of the channel.
//   - sample: the sample.
func compressIMA(s *adpcm.State, sample int) uint8 {
	step := int(adpcm.Steps[s.Index])
	delta, sign := absolute(sample - s.Predictor)
	code := uint8(min(7, delta*4/step) + sign)
	s.Predictor = adpcm.Clip16(s.Predictor + difference(step, code))
	s.Index = changeIndex(s.Index, code)
	return code
}

// compressWhole is [compressIMA] for the codecs that do not add half of a step.
func compressWhole(s *adpcm.State, sample int) uint8 {
	delta, sign := absolute(sample - s.Predictor)
	code := min(7, delta*4/int(adpcm.Steps[s.Index])) + sign
	adpcm.ExpandWhole(s, code)
	return uint8(code)
}

// compressQT is [compressIMA] for the codecs that round each part of the difference.
func compressQT(s *adpcm.State, sample int) uint8 {
	delta, code := absolute(sample - s.Predictor)
	step := int(adpcm.Steps[s.Index])
	for bit := 4; bit > 0; bit >>= 1 {
		if delta >= step {
			code |= bit
			delta -= step
		}
		step >>= 1
	}
	adpcm.ExpandQT(s, code)
	return uint8(code)
}

// compressMS is [compressIMA] for the Microsoft codec.
func compressMS(s *adpcm.State, sample int) uint8 {
	prediction := (s.Sample1*s.Coeff1 + s.Sample2*s.Coeff2) / 64
	delta, bias := sample-prediction, s.Step/2
	if delta < 0 {
		bias = -bias
	}
	level := min(max((delta+bias)/s.Step, -8), 7)
	s.Sample2, s.Sample1 = s.Sample1, adpcm.Clip16(prediction+level*s.Step)
	code := uint8(level & 15)
	s.Step = max(int(adpcm.Adaptation[code])*s.Step>>8, 16)
	return code
}

// compressYamaha is [compressIMA] for the Yamaha codec.
func compressYamaha(s *adpcm.State, sample int) uint8 {
	if s.Step == 0 {
		s.Predictor, s.Step = 0, 127
	}
	delta, sign := absolute(sample - s.Predictor)
	code := uint8(min(7, delta*4/s.Step) + sign)
	s.Predictor = adpcm.Clip16(s.Predictor + difference(s.Step, code))
	s.Step = changeYamaha(s.Step, code)
	return code
}

// search is the trellis search of the encoders. It implements [adpcm.Quantizer].
type search struct {
	trellis *adpcm.Trellis[adpcm.State]
	expand  expander

	// seen contains the number of the last sample for which a candidate had each value. Two candidates with the same value
	// have almost the same future, thus the search keeps only the first one.
	seen []uint32
}

// expander adds the candidates for one sample. The parameters are the same as for [adpcm.Quantizer].
type expander func(s *search, n *node, sample int, wide bool)

// node is a candidate.
type node = adpcm.Node[adpcm.State]

// Expand implements [adpcm.Quantizer].
func (s *search) Expand(_ *adpcm.Trellis[adpcm.State], n *node, sample int, wide bool) {
	s.expand(s, n, sample, wide)
}

// add adds a candidate. The result is nil if the search does not need it.
//
// Parameters:
//   - n: the candidate for the sample before.
//   - sample: the sample.
//   - decoded: the sample that the decoder gets.
//   - code: the code.
func (s *search) add(n *node, sample, decoded int, code uint8) *node {
	seen := &s.seen[uint16(decoded)]
	if *seen == s.trellis.Number {
		return nil
	}
	next := s.trellis.Add(n, sample-decoded, code)
	if next != nil {
		*seen = s.trellis.Number
	}
	return next
}

// addNear adds the candidates with the codes near the best one.
//
// Parameters:
//   - n: the candidate for the sample before.
//   - sample: the sample.
//   - step: the size of the step.
//   - wide: true to try three codes.
//   - finish: sets the size of the step in the new state.
func (s *search) addNear(n *node, sample, step int, wide bool, finish func(state *adpcm.State, code uint8)) {
	best := (sample - n.State.Predictor) * 4 / step
	low, high := best, best
	if wide {
		low, high = best-1, best+1
	}
	low, high = min(max(low, -7), 6), min(max(high, -6), 7)
	// There are two codes for the smallest difference, one for each sign.
	if low <= 0 {
		low--
	}
	if high < 0 {
		high--
	}
	for level := low; level <= high; level++ {
		code := uint8(level)
		if level < 0 {
			code = uint8(7 - level)
		}
		decoded := adpcm.Clip16(n.State.Predictor + difference(step, code))
		if next := s.add(n, sample, decoded, code); next != nil {
			next.State = n.State
			next.State.Predictor = decoded
			finish(&next.State, code)
		}
	}
}

// expandNodeIMA is the [expander] of the IMA codecs.
func expandNodeIMA(s *search, n *node, sample int, wide bool) {
	s.addNear(n, sample, int(adpcm.Steps[n.State.Index]), wide, func(state *adpcm.State, code uint8) {
		state.Index = changeIndex(state.Index, code)
	})
}

// expandNodeYamaha is the [expander] of the Yamaha codec.
func expandNodeYamaha(s *search, n *node, sample int, wide bool) {
	if n.State.Step == 0 {
		n.State.Predictor, n.State.Step = 0, 127
	}
	s.addNear(n, sample, n.State.Step, wide, func(state *adpcm.State, code uint8) {
		state.Step = changeYamaha(state.Step, code)
	})
}

// expandNodeMS is the [expander] of the Microsoft codec.
func expandNodeMS(s *search, n *node, sample int, wide bool) {
	state := &n.State
	prediction := (state.Sample1*state.Coeff1 + state.Sample2*state.Coeff2) / 64
	best := (sample - prediction) / state.Step
	low, high := best, best
	if wide {
		low, high = best-1, best+1
	}
	low, high = min(max(low, -8), 6), min(max(high, -7), 7)
	for level := low; level <= high; level++ {
		code := uint8(level & 15)
		decoded := adpcm.Clip16(prediction + level*state.Step)
		if next := s.add(n, sample, decoded, code); next != nil {
			next.State = adpcm.State{
				Sample1: decoded, Sample2: state.Sample1, Coeff1: state.Coeff1, Coeff2: state.Coeff2,
				Step: max(16, int(adpcm.Adaptation[code])*state.Step>>8),
			}
		}
	}
}

// startIMA starts each channel with its first sample and the index of the last packet.
//
// Parameters:
//   - out: the packet. The function adds a header of 4 bytes for each channel.
func (e *encoder) startIMA(out []byte) []byte {
	for c, samples := range e.samples {
		s := &e.states[c]
		s.Predictor = int(samples[0])
		out = binary.LittleEndian.AppendUint16(out, uint16(s.Predictor))
		out = append(out, uint8(s.Index), 0)
	}
	return out
}

// encodeWAV is [encoding.encode] of adpcm_ima_wav.
func encodeWAV(e *encoder, out []byte) []byte {
	out = e.startIMA(out)
	e.quantize(1, len(e.samples[0])-1, compressIMA, expandNodeIMA)
	return e.pack(out, 8, lowFirst)
}

// encodeAMV is [encoding.encode] of adpcm_ima_amv.
func encodeAMV(e *encoder, out []byte) []byte {
	out = binary.LittleEndian.AppendUint32(e.startIMA(out), uint32(e.parameters.FrameSize))
	s, count := &e.states[0], len(e.samples[0])
	if e.search == nil || count&1 == 0 {
		e.quantize(0, count, compressIMA, expandNodeIMA)
		return e.pack(out, 1, highFirst)
	}
	e.quantize(0, count-1, compressIMA, expandNodeIMA)
	// The C version compares the last sample with the first sample, because the search does not change the field for it.
	s.Predictor = int(e.samples[0][0])
	last := compressIMA(s, int(e.samples[0][count-1]))
	return append(e.pack(out, 1, highFirst), last<<4)
}

// encodeQT is [encoding.encode] of adpcm_ima_qt.
func encodeQT(e *encoder, out []byte) []byte {
	starts := e.states
	e.quantize(0, len(e.samples[0]), compressQT, expandNodeIMA)
	for c := range e.samples {
		// The header has only the high 9 bits of the sample.
		out = binary.BigEndian.AppendUint16(out, uint16(starts[c].Predictor&0xFF80|starts[c].Index))
		for i := 0; i < len(e.codes[c]); i += 2 {
			out = append(out, e.codes[c][i]|e.codes[c][i+1]<<4)
		}
	}
	return out
}

// encodeSWF is [encoding.encode] of adpcm_swf.
func encodeSWF(e *encoder, out []byte) []byte {
	const codeBits = 4
	w := bitio.NewWriter(out)
	w.Bits(2, codeBits-2)
	for c, samples := range e.samples {
		s := &e.states[c]
		s.Predictor, s.Index = int(samples[0]), min(s.Index, 63) // The index has 6 bits.
		w.Bits(16, uint32(uint16(samples[0])))
		w.Bits(6, uint32(s.Index))
	}
	e.quantize(1, len(e.samples[0])-1, compressIMA, expandNodeIMA)
	for i := range e.codes[0] {
		for c := range e.samples {
			w.Bits(codeBits, uint32(e.codes[c][i]))
		}
	}
	return w.Bytes()
}

// encodeMS is [encoding.encode] of adpcm_ms.
func encodeMS(e *encoder, out []byte) []byte {
	const predictor = 0 // The encoder does not try the other factors.
	states := e.states[:len(e.samples)]
	for c := range states {
		s := &states[c]
		s.Coeff1, s.Coeff2 = adpcm.AdaptCoeff1[predictor], adpcm.AdaptCoeff2[predictor]
		s.Step = max(s.Step, 16)
		s.Sample2, s.Sample1 = int(e.samples[c][0]), int(e.samples[c][1])
		out = append(out, predictor)
	}
	for _, field := range []func(s *adpcm.State) int{
		func(s *adpcm.State) int { return s.Step },
		func(s *adpcm.State) int { return s.Sample1 },
		func(s *adpcm.State) int { return s.Sample2 },
	} {
		for c := range states {
			out = binary.LittleEndian.AppendUint16(out, uint16(field(&states[c])))
		}
	}
	e.quantize(2, len(e.samples[0])-2, compressMS, expandNodeMS)
	return e.pack(out, 1, highFirst)
}

// encodeArgo is [encoding.encode] of adpcm_argo.
func encodeArgo(e *encoder, out []byte) []byte {
	const lowestShift, highestShift = 2, 17
	for c, samples := range e.samples {
		start := e.states[c]
		least, shift, second := math.MaxInt, lowestShift, false
	search:
		for i := lowestShift; i <= highestShift; i++ {
			for _, useSecond := range []bool{false, true} {
				s := start
				total := compressArgo(&s, samples, nil, i, useSecond)
				if total < least {
					least, shift, second = total, i, useSecond
				}
				if total == 0 {
					break search
				}
			}
		}
		header := (shift - lowestShift) << 4
		if second {
			header |= 4
		}
		at := len(out) + 1
		out = append(append(out, byte(header)), make([]byte, len(samples)/2)...)
		compressArgo(&e.states[c], samples, out[at:], shift, second)
	}
	return out
}

// compressArgo encodes a block for one channel. It returns the sum of all errors.
//
// Parameters:
//   - s: the state of the channel.
//   - samples: the samples.
//   - out: the memory for the codes. If it is nil, the function only calculates the error.
//   - shift, second: refer to [adpcm.ExpandArgo].
func compressArgo(s *adpcm.State, samples []int16, out []byte, shift int, second bool) (total int) {
	for i, sample := range samples {
		code := 4*int(sample) - 4*s.Sample1
		if second {
			code -= 4*s.Sample1 - 4*s.Sample2
		}
		code = code >> shift & 15
		decoded := adpcm.ExpandArgo(s, code, shift, second)
		delta, _ := absolute(int(sample) - int(decoded))
		total += delta
		if out != nil {
			out[i/2] |= uint8(code) << (4 * (^i & 1))
		}
	}
	return total
}
