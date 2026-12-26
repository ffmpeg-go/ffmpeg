// G.726 codec
// Copyright (c) 2004 Roman Shaposhnik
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

// Ported to Go from libavcodec/g726.c in FFmpeg 9.1.

// Package g726 contains the decoders and the encoders of the ITU-T G.726 codec.
//
// The codec has 2 to 5 bits for each sample. The bits are the difference to a prediction. There are two orders of the bits in a
// byte: "g726" starts with the high bits, and "g726le" starts with the low bits.
package g726

import (
	"errors"
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// variant describes one order of the bits.
type variant struct {
	name, decoderName, encoderName string

	newReader func(data []byte) bitReader
	newWriter func(buffer []byte) bitWriter
}

// bitReader reads the codes.
type bitReader interface{ Bits(n int) uint32 }

// bitWriter writes the codes.
type bitWriter interface {
	Bits(n int, v uint32)
	Bytes() []byte
}

func init() {
	for _, v := range []variant{
		{
			"g726", "G.726 ADPCM", "G.726 ADPCM",
			func(data []byte) bitReader { r := bitio.NewReader(data); return &r },
			func(buffer []byte) bitWriter { w := bitio.NewWriter(buffer); return &w },
		},
		{
			"g726le", "G.726 ADPCM little-endian", `G.726 little endian ADPCM ("right-justified")`,
			func(data []byte) bitReader { r := bitio.NewLittleReader(data); return &r },
			func(buffer []byte) bitWriter { w := bitio.NewLittleWriter(buffer); return &w },
		},
	} {
		d := avcodec.Descriptor{Name: v.name, LongName: v.decoderName, ID: v.id(), Type: avcodec.Audio}
		avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{Descriptor: d, New: v.newDecoder})
		d.LongName, d.Options = v.encoderName, []string{"b", "code_size", "strict"}
		avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
			Descriptor: d, SampleFormats: []avutil.SampleFormat{avutil.SampleS16}, SmallLastFrame: true, New: v.newEncoder,
		})
	}
}

// id returns the codec.
func (v variant) id() avcodec.ID { return avcodec.ID("adpcm_" + v.name) }

// These are the limits for the number of bits in a code.
const (
	fewestBits = 2
	mostBits   = 5
	usualBits  = 4
)

// float is a number with 11 bits: a sign, an exponent of 4 bits, and 6 bits for the other part. The standard uses this type for
// the factors and samples of the prediction.
type float struct {
	sign     int // -1 for a negative number, or 0.
	exponent int
	fraction int
}

// zero is the number zero.
var zero = float{fraction: 1 << 5}

// newFloat converts an integer.
//
// Parameters:
//   - v: the number.
func newFloat(v int) float {
	if v == 0 {
		return zero
	}
	sign := v >> 63
	size := (v ^ sign) - sign
	exponent := bits.Len(uint(size))
	return float{sign, exponent, size << 6 >> (exponent & 63)}
}

// multiply returns the product of two numbers.
//
// Parameters:
//   - other: the second number.
func (f float) multiply(other float) int {
	const unit = 19
	result := (f.fraction*other.fraction + 0x30) >> 4 << ((f.exponent + other.exponent) & 63) >> unit
	sign := f.sign ^ other.sign // The signs are random, thus a condition is slow.
	return int(int16((result ^ sign) - sign))
}

// tables contains the constants for one size of the codes.
type tables struct {
	limits      []int   // The largest logarithm of a difference for each code.
	differences []int16 // The logarithm of the difference for each code.
	scales      []int16 // The effect of each code on the scale.
	speeds      []uint8 // The effect of each code on the speed of the adaptation.
}

// These are the tables for all sizes of the codes, from 2 to 5 bits.
var allTables = [...]tables{
	{
		limits:      []int{260},
		differences: []int16{116, 365, 365, 116},
		scales:      []int16{-22, 439, 439, -22},
		speeds:      []uint8{0, 7, 7, 0},
	},
	{
		limits:      []int{7, 217, 330},
		differences: []int16{math.MinInt16, 135, 273, 373, 373, 273, 135, math.MinInt16},
		scales:      []int16{-4, 30, 137, 582, 582, 137, 30, -4},
		speeds:      []uint8{0, 1, 2, 7, 7, 2, 1, 0},
	},
	{
		limits: []int{-125, 79, 177, 245, 299, 348, 399},
		differences: []int16{
			math.MinInt16, 4, 135, 213, 273, 323, 373, 425, 425, 373, 323, 273, 213, 135, 4, math.MinInt16,
		},
		scales: []int16{-12, 18, 41, 64, 112, 198, 355, 1122, 1122, 355, 198, 112, 64, 41, 18, -12},
		speeds: []uint8{0, 0, 0, 1, 1, 1, 3, 7, 7, 3, 1, 1, 1, 0, 0, 0},
	},
	{
		limits: []int{-122, -16, 67, 138, 197, 249, 297, 338, 377, 412, 444, 474, 501, 527, 552},
		differences: []int16{
			math.MinInt16, -66, 28, 104, 169, 224, 274, 318, 358, 395, 429, 459, 488, 514, 539, 566,
			566, 539, 514, 488, 459, 429, 395, 358, 318, 274, 224, 169, 104, 28, -66, math.MinInt16,
		},
		scales: []int16{
			14, 14, 24, 39, 40, 41, 58, 100, 141, 179, 219, 280, 358, 440, 529, 696,
			696, 529, 440, 358, 280, 219, 179, 141, 100, 58, 41, 40, 39, 24, 14, 14,
		},
		speeds: []uint8{0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 2, 3, 4, 5, 6, 6, 6, 6, 5, 4, 3, 2, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0},
	},
}

// state is the state of the decoder. The encoder also uses it, because it must know the samples that the decoder gets.
type state struct {
	*tables
	codeSize int

	// The prediction uses the last two samples and the last six differences.
	samples     [2]float
	poles       [2]int
	differences [6]float
	zeros       [6]int
	signs       [2]int // The signs of the last differences with the second part of the prediction.
	isTone      bool

	speed              int // The part of the fast scale in the next scale.
	fastMean, slowMean int // Two means of the effect on the speed.
	fast, slow         int // The two parts of the scale.
	scale              int

	prediction int
	zeroPart   int // The part of the prediction from the differences.
}

// newState returns the state at the start.
//
// Parameters:
//   - codeSize: the number of bits in a code.
func newState(codeSize int) state {
	const scale = 544
	return state{
		tables: &allTables[codeSize-fewestBits], codeSize: codeSize,
		samples: [2]float{zero, zero}, differences: [6]float{zero, zero, zero, zero, zero, zero}, signs: [2]int{1, 1},
		fast: scale, slow: scale << 6, scale: scale,
	}
}

// sign returns -1 for a negative number and 1 for other numbers.
//
// Parameters:
//   - v: the number.
func sign(v int) int {
	if v < 0 {
		return -1
	}
	return 1
}

// signOrZero is [sign], but the result for zero is zero.
func signOrZero(v int) int {
	if v == 0 {
		return 0
	}
	return sign(v)
}

// clip limits a number.
//
// Parameters:
//   - v: the number.
//   - limit: the largest value. The smallest value is its opposite.
func clip(v, limit int) int { return min(max(v, -limit), limit) }

// quantize returns the code for a difference.
//
// Parameters:
//   - difference: the difference between the sample and the prediction.
func (s *state) quantize(difference int) int {
	size := max(difference, -difference)
	exponent := max(bits.Len(uint(size))-1, 0)
	logarithm := exponent<<7 + size<<7>>exponent&127 - s.scale>>2
	code := 0
	for code < len(s.limits) && s.limits[code] < logarithm {
		code++
	}
	if difference < 0 {
		code = ^code
	}
	if s.codeSize != fewestBits && code == 0 {
		code = -1
	}
	return code & (1<<s.codeSize - 1)
}

// difference returns the size of the difference for a code.
//
// Parameters:
//   - code: the code.
func (s *state) difference(code int) int {
	logarithm := int(s.tables.differences[code]) + s.scale>>2
	if logarithm < 0 {
		return 0
	}
	return (1<<7 + logarithm&127) << (logarithm >> 7 & 15) >> 7
}

// decode returns the sample for a code.
//
// Parameters:
//   - code: the code.
func (s *state) decode(code int) int16 {
	difference := s.difference(code)

	// A large difference during a tone is the start of a different sound. Then the old factors are not correct.
	whole, part := s.slow>>15, s.slow>>10&31
	limit := (32 + part) << whole
	if whole > 9 {
		limit = 31 << 10
	}
	isChange := s.isTone && difference > 3*limit>>2
	negative := -(code >> (s.codeSize - 1)) // The highest bit of the code is the sign.
	difference = (difference ^ negative) - negative
	sample := int(int16(s.prediction + difference))
	s.adapt(difference, isChange)

	s.samples[1], s.samples[0] = s.samples[0], newFloat(sample)
	for i := len(s.differences) - 1; i > 0; i-- {
		s.differences[i] = s.differences[i-1]
	}
	s.differences[0] = newFloat(difference)
	s.differences[0].sign = negative // A difference of zero also has a sign.
	s.isTone = s.poles[1] < -11776

	s.changeScale(code, isChange)
	s.predict()
	return int16(min(max(sample*4, -0xFFFF), 0xFFFF))
}

// adapt changes the factors of the prediction.
//
// Parameters:
//   - difference: the difference.
//   - isChange: true to set all factors to zero.
func (s *state) adapt(difference int, isChange bool) {
	present := signOrZero(s.zeroPart + difference)
	if isChange {
		s.poles, s.zeros = [2]int{}, [6]int{}
	} else {
		change := min(max(-s.poles[0]*s.signs[0]*present>>5, -256), 255)
		s.poles[1] = clip(s.poles[1]+128*present*s.signs[1]+change-s.poles[1]>>7, 12288)
		s.poles[0] = clip(s.poles[0]+192*present*s.signs[0]-s.poles[0]>>8, 15360-s.poles[1])
		step := 128 * signOrZero(difference)
		for i := range s.zeros {
			sign := s.differences[i].sign
			s.zeros[i] += (step ^ sign) - sign - s.zeros[i]>>8
		}
	}
	s.signs[1], s.signs[0] = s.signs[0], present
	if present == 0 {
		s.signs[0] = 1
	}
}

// changeScale calculates the scale for the next code.
//
// Parameters:
//   - code: the code.
//   - isChange: true to use only the fast scale.
func (s *state) changeScale(code int, isChange bool) {
	speed := int(s.speeds[code]) << 4
	s.fastMean += speed + -s.fastMean>>5
	s.slowMean += speed + -s.slowMean>>7
	if isChange {
		s.speed = 256
	} else {
		s.speed += -s.speed >> 4
		distance := s.fastMean<<2 - s.slowMean
		if s.scale <= 1535 || s.isTone || max(distance, -distance) >= s.slowMean>>3 {
			s.speed += 32
		}
	}
	s.fast = min(max(s.scale+int(s.scales[code])+-s.scale>>5, 544), 5120)
	s.slow += s.fast + -s.slow>>6
	part := min(s.speed>>2, 64)
	s.scale = (s.slow + (s.fast-s.slow>>6)*part) >> 6
}

// predict calculates the prediction for the next sample.
func (s *state) predict() {
	sum := 0
	for i, factor := range s.zeros {
		sum += newFloat(factor >> 2).multiply(s.differences[i])
	}
	s.zeroPart = sum >> 1
	for i, factor := range s.poles {
		sum += newFloat(factor >> 2).multiply(s.samples[i])
	}
	s.prediction = sum >> 1
}

// decoder converts packets to frames.
type decoder struct {
	variant
	stream avcodec.Parameters
	state  state
	frame  avutil.Frame
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func (v variant) newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	if stream.Layout.Channels > 1 {
		return nil, errors.New("G.726 with more than one channel is not supported")
	}
	size := stream.BitsPerCodedSample
	if size < fewestBits || size > mostBits {
		return nil, fmt.Errorf("invalid number of bits %d", size)
	}
	d := &decoder{variant: v, stream: *stream, state: newState(size)}
	d.stream.Layout, d.stream.SampleFormat = avutil.DefaultLayout(1), avutil.SampleS16
	if d.stream.SampleRate == 0 {
		d.stream.SampleRate = 8000
	}
	return d, nil
}

// Parameters returns the format of the frames.
func (d *decoder) Parameters() *avcodec.Parameters { return &d.stream }

// Flush implements [avcodec.Flusher].
func (d *decoder) Flush() { d.state = newState(d.state.codeSize) }

// Decode makes a frame from one packet.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil || len(packet.Data) == 0 {
		return nil
	}
	f := &d.frame
	f.SampleFormat, f.SampleRate, f.Layout = d.stream.SampleFormat, d.stream.SampleRate, d.stream.Layout
	f.Samples = len(packet.Data) * 8 / d.state.codeSize
	f.PTS, f.Duration, f.Key = packet.PTS, packet.Duration, true
	f.AllocateAudio()
	defer f.Release()
	in, out := d.newReader(packet.Data), avutil.View[int16](f.Data[0])
	for i := range out {
		out[i] = d.state.decode(int(in.Bits(d.state.codeSize)))
	}
	return emit(f)
}

// encoder converts frames to packets.
type encoder struct {
	variant
	parameters avcodec.Parameters
	state      state
	buffer     []byte
}

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - options: the options of the encoder.
func (v variant) newEncoder(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
	size, rate := options.Int("code_size", usualBits, fewestBits, mostBits), frames.SampleRate
	bitRate := options.Int("b", 0, 0, math.MaxInt64)
	if options.Compliance() > avutil.ComplianceUnofficial && rate != 8000 {
		return nil, errors.New("sample rates other than 8 kHz are not allowed when the compliance level is higher than unofficial")
	}
	if frames.Layout.Channels != 1 {
		return nil, errors.New("only mono is supported")
	}
	if bitRate != 0 {
		size = min(max((bitRate+rate/2)/rate, fewestBits), mostBits)
	}
	e := &encoder{variant: v, parameters: *frames, state: newState(size)}
	p := &e.parameters
	p.ID, p.Tag, p.BitRate, p.BitsPerCodedSample = v.id(), 0, int64(size*rate), size
	p.FrameSize = [...]int{4096, 2736, 2048, 1640}[size-fewestBits] // A packet has approximately 1024 full bytes.
	return e, nil
}

// Parameters returns the format of the packets.
func (e *encoder) Parameters() *avcodec.Parameters { return &e.parameters }

// Encode makes a packet from one frame.
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame == nil {
		return nil
	}
	w := e.newWriter(e.buffer[:0])
	for _, sample := range avutil.View[int16](frame.Data[0])[:frame.Samples] {
		code := e.state.quantize(int(sample)/4 - e.state.prediction)
		e.state.decode(code)
		w.Bits(e.state.codeSize, uint32(code))
	}
	e.buffer = w.Bytes()
	var packet avcodec.Packet
	defer packet.Release()
	packet.Allocate(len(e.buffer))
	copy(packet.Data, e.buffer)
	packet.SetAudioTimes(frame, 0)
	return emit(&packet)
}
