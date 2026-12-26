// G.722 codec
// Copyright (c) CMU 1993 Computer Science, Speech Group; Copyright (c) 2005 Steve Underwood
// Copyright (c) 2009 Kenan Gillet; Copyright (c) 2010 Martin Storsjo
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

// Ported to Go from libavcodec/g722.c, libavcodec/g722dsp.c and libavcodec/g722dec.c in FFmpeg 9.1.

// Package g722 contains the decoder and the encoder of the ITU-T G.722 codec.
//
// The codec divides the sound into two bands with half of the sample rate. Each byte has 6 bits for the low band and 2 bits
// for the high band. For each band, the bits are the difference to a prediction.
package g722

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// ID is the name of the codec.
const ID avcodec.ID = "adpcm_g722"

// descriptor describes the decoder and the encoder.
var descriptor = avcodec.Descriptor{Name: "g722", LongName: "G.722 ADPCM", ID: ID, Type: avcodec.Audio}

func init() {
	decoding := descriptor
	decoding.Options = []string{"bits_per_codeword"}
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{Descriptor: decoding, New: newDecoder})
}

// These tables convert a code to a difference, for a scale of 1024. The first bits of the longer codes are the same.
var (
	highDifferences = [4]int16{-926, -202, 926, 202}
	lowDifferences4 = [16]int16{
		0, -2557, -1612, -1121, -786, -530, -323, -150,
		2557, 1612, 1121, 786, 530, 323, 150, 0,
	}
	lowDifferences5 = [32]int16{
		-35, -35, -2919, -2195, -1765, -1458, -1219, -1023,
		-858, -714, -587, -473, -370, -276, -190, -110,
		2919, 2195, 1765, 1458, 1219, 1023, 858, 714,
		587, 473, 370, 276, 190, 110, 35, -35,
	}
	lowDifferences6 = [64]int16{
		-17, -17, -17, -17, -3101, -2738, -2376, -2088,
		-1873, -1689, -1535, -1399, -1279, -1170, -1072, -982,
		-899, -822, -750, -682, -618, -558, -501, -447,
		-396, -347, -300, -254, -211, -170, -130, -91,
		3101, 2738, 2376, 2088, 1873, 1689, 1535, 1399,
		1279, 1170, 1072, 982, 899, 822, 750, 682,
		618, 558, 501, 447, 396, 347, 300, 254,
		211, 170, 130, 91, 54, 17, -54, -17,
	}
)

// These tables give the change of the logarithm of the scale for each code.
var (
	highLogSteps = [2]int32{798, -214}
	lowLogSteps  = [16]int32{
		-60, 3042, 1198, 538, 334, 172, 58, -30,
		3042, 1198, 538, 334, 172, 58, -30, -60,
	}
)

// powers contains the powers of two from 11 to 12 in 32 steps.
var powers = [32]int32{
	2048, 2093, 2139, 2186, 2233, 2282, 2332, 2383,
	2435, 2489, 2543, 2599, 2656, 2714, 2774, 2834,
	2896, 2960, 3025, 3091, 3158, 3228, 3298, 3371,
	3444, 3520, 3597, 3676, 3756, 3838, 3922, 4008,
}

// band is the state of one band.
type band struct {
	prediction int32 // The prediction for the next sample.

	// The prediction has two parts. The first one uses the last two samples, and the second one the last six differences.
	last        int32    // The last sample.
	poles       [2]int32 // The factors for the last samples.
	zeros       [6]int32 // The factors for the last differences.
	differences [6]int32 // The last differences, with two times their value.
	zeroPart    int32    // The second part of the prediction.
	negative    [2]bool  // The signs of the last two samples without the first part of the prediction.

	logScale, scale int32
}

// clip limits a number.
//
// Parameters:
//   - v: the number.
//   - limit: the largest value. The smallest value is its opposite.
func clip(v, limit int32) int32 { return min(max(v, -limit), limit) }

// clip16 limits a number to the range of a 16-bit sample.
//
// Parameters:
//   - v: the number.
func clip16(v int32) int32 { return min(max(v, math.MinInt16), math.MaxInt16) }

// sign returns -1 if the value is true. Otherwise, it returns 1.
func sign(isNegative bool) int32 {
	if isNegative {
		return -1
	}
	return 1
}

// adapt changes the prediction after a new difference.
//
// Parameters:
//   - difference: the difference between the sample and the prediction.
func (b *band) adapt(difference int32) {
	negative := b.zeroPart+difference < 0
	same0, same1 := sign(negative != b.negative[0]), sign(negative != b.negative[1])
	b.negative[1], b.negative[0] = b.negative[0], negative
	b.poles[1] = clip(-same0*clip(b.poles[0], 8191)>>5+same1*128+b.poles[1]*127>>7, 12288)
	b.poles[0] = clip(192*same0+b.poles[0]*255>>8, 15360-b.poles[1])
	b.zeroPart = b.filter(difference)

	sample := clip16((b.prediction + difference) * 2)
	b.prediction = clip16(b.zeroPart + b.poles[0]*sample>>15 + b.poles[1]*b.last>>15)
	b.last = sample
}

// filter returns the part of the prediction that uses the last differences, and changes its factors.
//
// Parameters:
//   - difference: the new difference.
func (b *band) filter(difference int32) (sum int32) {
	change := int32(128)
	if difference == 0 {
		change = 0
	}
	next := difference * 2
	for i := range b.zeros {
		last := b.differences[i]
		// The mask is -1 if the signs are different, and 0 if they are the same.
		mask := (last ^ difference) >> 31
		zero := int32(int16(b.zeros[i]*255>>8 + (change ^ mask - mask)))
		sum += next * zero >> 15
		b.zeros[i], b.differences[i], next = zero, next, last
	}
	return sum
}

// setScale calculates the scale from its logarithm.
//
// Parameters:
//   - offset: the logarithm of the unit.
func (b *band) setScale(offset int32) {
	v := b.logScale - offset<<11
	power, shift := powers[v>>6&31], v>>11
	if shift < 0 {
		b.scale = power >> -shift
	} else {
		b.scale = power << shift
	}
}

// updateLow changes the state of the low band.
//
// Parameters:
//   - code: the high 4 bits of the code. The other bits have no effect on the state.
func (b *band) updateLow(code int) {
	b.adapt(b.scale * int32(lowDifferences4[code&15]) >> 10)
	b.logScale = min(max(b.logScale*127>>7+lowLogSteps[code&15], 0), 18432)
	b.setScale(8)
}

// updateHigh changes the state of the high band.
//
// Parameters:
//   - difference: the difference of the code.
//   - code: the code.
func (b *band) updateHigh(difference int32, code int) {
	b.adapt(difference)
	b.logScale = min(max(b.logScale*127>>7+highLogSteps[code&1], 0), 22528)
	b.setScale(10)
}

// highDifference returns the difference for a code of the high band.
//
// Parameters:
//   - code: the code.
func (b *band) highDifference(code int) int32 { return b.scale * int32(highDifferences[code&3]) >> 10 }

// clip15 limits a sample of a band to 15 bits.
//
// Parameters:
//   - v: the sample.
func clip15(v int32) int32 { return min(max(v, -1<<14), 1<<14-1) }

// newBands returns the state of both bands at the start.
func newBands() (low, high band) { return band{scale: 8}, band{scale: 2} }

// These are the values of the filter that divides or joins the bands.
const (
	filterSize  = 24
	filterDelay = filterSize - 2
	historySize = 1024
)

// history contains the last samples for the filter.
type history struct {
	samples  [historySize]int16
	position int
}

// filter adds two samples and returns the sums of the even and of the odd samples.
//
// Parameters:
//   - first, second: the samples.
func (h *history) filter(first, second int32) (even, odd int32) {
	if h.position+2 > historySize || h.position < filterDelay {
		copy(h.samples[:filterDelay], h.samples[max(h.position-filterDelay, 0):])
		h.position = filterDelay
	}
	s := (*[filterSize]int16)(h.samples[h.position-filterDelay:])
	h.position += 2
	s[22], s[23] = int16(first), int16(second)
	odd = int32(s[0])*3 - int32(s[2])*11 + int32(s[4])*12 + int32(s[6])*32 - int32(s[8])*210 + int32(s[10])*951 +
		int32(s[12])*3876 - int32(s[14])*805 + int32(s[16])*362 - int32(s[18])*156 + int32(s[20])*53 - int32(s[22])*11
	even = -int32(s[1])*11 + int32(s[3])*53 - int32(s[5])*156 + int32(s[7])*362 - int32(s[9])*805 + int32(s[11])*3876 +
		int32(s[13])*951 - int32(s[15])*210 + int32(s[17])*32 + int32(s[19])*12 - int32(s[21])*11 + int32(s[23])*3
	return even, odd
}

// decoder converts packets to frames.
type decoder struct {
	stream    avcodec.Parameters
	spare     int     // The number of low bits in each byte that are not part of the code.
	table     []int16 // The differences of the low band.
	low, high band
	history   history
	frame     avutil.Frame
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options of the decoder.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{stream: *stream, spare: 8 - options.Int("bits_per_codeword", 8, 6, 8)}
	d.table = [...][]int16{lowDifferences6[:], lowDifferences5[:], lowDifferences4[:]}[d.spare]
	d.low, d.high = newBands()
	d.stream.Layout, d.stream.SampleFormat = avutil.DefaultLayout(1), avutil.SampleS16
	if d.stream.SampleRate == 0 {
		d.stream.SampleRate = 16000
	}
	return d, nil
}

// Parameters returns the format of the frames.
func (d *decoder) Parameters() *avcodec.Parameters { return &d.stream }

// Decode makes a frame from one packet.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil || len(packet.Data) == 0 {
		return nil
	}
	f := &d.frame
	f.SampleFormat, f.SampleRate, f.Layout, f.Samples = d.stream.SampleFormat, d.stream.SampleRate, d.stream.Layout, 2*len(packet.Data)
	f.PTS, f.Duration, f.Key = packet.PTS, packet.Duration, true
	f.AllocateAudio()
	defer f.Release()
	out := avutil.View[int16](f.Data[0])
	for i, b := range packet.Data {
		highCode, lowCode := int(b>>6), int(b&63)>>d.spare
		low := clip15(d.low.scale*int32(d.table[lowCode])>>10 + d.low.prediction)
		d.low.updateLow(lowCode >> (2 - d.spare))
		difference := d.high.highDifference(highCode)
		high := clip15(difference + d.high.prediction)
		d.high.updateHigh(difference, highCode)

		even, odd := d.history.filter(low+high, low-high)
		out[2*i], out[2*i+1] = int16(clip16(even>>11)), int16(clip16(odd>>11))
	}
	return emit(f)
}
