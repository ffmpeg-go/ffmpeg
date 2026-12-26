// Copyright (c) 2000, 2001 Fabrice Bellard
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

// Ported to Go from libavcodec/mpegaudioenc.c in FFmpeg 9.1.

package mpegaudio

import (
	"fmt"
	"math"
	"math/bits"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	register := func(name, longName string, newQuantizer func() quantizer) {
		avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
			Descriptor:    avcodec.Descriptor{Name: name, LongName: longName, ID: MP2, Type: avcodec.Audio, Options: []string{"b"}},
			SampleFormats: []avutil.SampleFormat{avutil.SampleS16},
			SampleRates:   []int{44100, 48000, 32000, 22050, 24000, 16000},
			Layouts:       []avutil.ChannelLayout{avutil.Mono, avutil.Stereo},
			New: func(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
				return newEncoder(frames, options, newQuantizer())
			},
		})
	}
	register("mp2", "MP2 (MPEG audio layer 2)", newFloatQuantizer)
	register("mp2fixed", "MP2 fixed point (MPEG audio layer 2)", newFixedQuantizer)
}

const (
	parts       = 3  // Each part of a frame can have its own scale factors.
	partSamples = 12 // The number of samples of a band in each part.
)

// quantSNR contains the signal-to-noise ratio of each type of quantization in units of 0.1 dB.
var quantSNR = [17]int{70, 110, 160, 208, 253, 316, 378, 439, 499, 559, 620, 680, 740, 800, 861, 920, 980}

// maskRatios contains the ratio between the signal and the noise that it hides, for each band in units of 0.1 dB. The
// encoder has no better model of the ear. The values are from the project toolame.
var maskRatios = [bands]int{
	300, 170, 160, 100, 30, 120, 80, 25, 50, 50, 60, 60, 50, 60, 100, 60,
	-40, -100, -210, -300, -420, -550, -680, -750, -750, -750, -750, -750, -910, -1070, -1100, -1080,
}

// scaleCounts contains the number of scale factors in the frame for each code.
var scaleCounts = [4]int{3, 2, 1, 2}

// powerOfThirds returns 2 to the power of n/3.
//
// Parameters:
//   - n: the number.
func powerOfThirds(n int) float64 {
	whole := int(math.Floor(float64(n) / 3))
	return math.Ldexp([3]float64{1, 1.2599210498948731648, 1.5874010519681994748}[n-3*whole], whole)
}

// scaleLimits contains the largest sample for each scale factor.
var scaleLimits = func() (t [64]int32) {
	for i := range t {
		t[i] = max(int32(powerOfThirds(3-i)*(1<<20)), 1)
	}
	return t
}()

// quantizer changes a sample to the number of a step.
type quantizer interface {
	// quantize returns the step for a sample.
	//
	// Parameters:
	//   - sample: the sample.
	//   - scale: the scale factor.
	//   - steps: the number of steps.
	quantize(sample int32, scale uint8, steps int32) int32
}

// floatQuantizer uses floating-point numbers. It contains the inverse of each scale factor.
type floatQuantizer [64]float32

// newFloatQuantizer makes a [floatQuantizer].
func newFloatQuantizer() quantizer {
	q := &floatQuantizer{}
	for i := range q {
		q[i] = float32(powerOfThirds(i-3) / (1 << 20))
	}
	return q
}

// quantize implements [quantizer].
func (q *floatQuantizer) quantize(sample int32, scale uint8, steps int32) int32 {
	a := float32(float32(sample) * q[scale&63])
	return int32((float64(a) + 1) * float64(steps) * 0.5)
}

// fixedQuantizer uses integers. It contains a shift and a factor for each scale factor.
type fixedQuantizer [64]struct {
	shift  int
	factor int32
}

// fixedPrecision is the number of bits after the point in a [fixedQuantizer].
const fixedPrecision = 15

// newFixedQuantizer makes a [fixedQuantizer].
func newFixedQuantizer() quantizer {
	q := &fixedQuantizer{}
	for i := range q {
		q[i].shift, q[i].factor = 21-fixedPrecision-i/3, int32((1<<fixedPrecision)*powerOfThirds(i%3))
	}
	return q
}

// quantize implements [quantizer].
func (q *fixedQuantizer) quantize(sample int32, scale uint8, steps int32) int32 {
	e := &q[scale&63]
	if e.shift < 0 {
		sample <<= uint(-e.shift)
	} else {
		sample >>= uint(e.shift)
	}
	sample = max(sample*e.factor>>fixedPrecision+1<<fixedPrecision, 0)
	return int32(uint32(sample) * uint32(steps) >> (fixedPrecision + 1))
}

// encoder converts frames to packets of layer 2.
type encoder struct {
	quantizer
	parameters avcodec.Parameters
	header     Header
	table      [][]uint8 // The types of quantization. Refer to [allocations].
	frameBits  int       // The size of a frame without padding.
	fraction   int       // The part of a byte that is not in the frames yet, in units of 1/65536.
	increment  int       // The number to add to the fraction for each frame.
	channels   [maxChannels]encoderChannel
	writer     []byte // The memory of the packets.
}

// encoderChannel is the state of one channel.
type encoderChannel struct {
	filter  analysisFilter
	samples [parts][partSamples][bands]int32
	encoderBands
}

// encoderBands is the description of the bands in a frame.
type encoderBands struct {
	scales     [bands][parts]uint8 // The scale factors.
	codes      [bands]uint8        // They tell which scale factors are equal.
	allocation [bands]uint8        // Zero for an empty band. Other numbers are 1 plus the index in the table.
}

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - options: the options of the encoder.
//   - q: the quantizer.
func newEncoder(frames *avcodec.Parameters, options *avutil.Options, q quantizer) (avcodec.Encoder, error) {
	bitRate, rate := options.Int("b", 0, 0, math.MaxInt32), frames.SampleRate
	index := slices.Index(sampleRates[:], rate)
	low := index < 0
	if low {
		if index = slices.Index(sampleRates[:], rate*2); index < 0 {
			return nil, fmt.Errorf("%d Hz not supported", rate)
		}
	}
	e := &encoder{quantizer: q, parameters: *frames}
	e.header = Header{Layer: 2, RateIndex: index, LowRate: low, Mode: Stereo, Original: true}
	rates := &bitRates[0][1]
	if low {
		e.header.RateIndex += 3
		rates = &bitRates[1][1]
	}
	if frames.Layout.Channels == 1 {
		e.header.Mode = Mono
	}
	if bitRate == 0 {
		e.header.BitRateIndex = LastBitRate
	} else if e.header.BitRateIndex = slices.Index(rates[:], uint16(min(bitRate/1000, math.MaxUint16))); e.header.BitRateIndex < 1 {
		return nil, fmt.Errorf("bitrate %d is not allowed in mp2", bitRate/1000)
	}
	kilobits := int(rates[e.header.BitRateIndex])
	size := float32(float64(float32(kilobits*1000*maxFrameSize)) / (float64(rate) * 8))
	e.frameBits = int(size) * 8
	e.increment = int((float64(size) - math.Floor(float64(size))) * 65536)
	e.table = allocations(kilobits, frames.Layout.Channels, rate, low)

	p := &e.parameters
	p.ID, p.Tag, p.FrameSize, p.InitialPadding = MP2, 0, maxFrameSize, 512-bands+1
	if p.BitRate = int64(bitRate); bitRate == 0 {
		p.BitRate = int64(kilobits) * 1000
	}
	return e, nil
}

// Parameters returns the format of the packets.
func (e *encoder) Parameters() *avcodec.Parameters { return &e.parameters }

// Encode implements [avcodec.Encoder]. Each frame gives one packet.
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame == nil {
		return nil
	}
	samples := avutil.View[int16](frame.Data[0])
	channels := e.channels[:e.parameters.Layout.Channels]
	for c := range channels {
		ch := &channels[c]
		for i := range parts * partSamples {
			ch.filter.split(&ch.samples[i/partSamples][i%partSamples], samples[c+i*bands*len(channels):], len(channels))
		}
		for band := range e.table {
			ch.selectScales(band)
		}
	}
	e.header.Padding = false
	size := e.frameBits
	if e.fraction += e.increment; e.fraction >= 1<<16 {
		e.fraction -= 1 << 16
		e.header.Padding = true
		size += 8
	}
	e.allocate(channels, size)

	w := bitio.NewWriter(slices.Grow(e.writer[:0], size/8+8))
	e.write(&w, channels)
	e.writer = w.Bytes()
	var packet avcodec.Packet
	defer packet.Release()
	packet.Allocate(size / 8)
	clear(packet.Data[copy(packet.Data, e.writer):])
	packet.SetAudioTimes(frame, e.parameters.InitialPadding)
	return emit(&packet)
}

// difference returns the class of a difference between two scale factors.
//
// Parameters:
//   - v: the difference.
func difference(v int) int {
	switch {
	case v <= -3:
		return 0
	case v < 0:
		return 1
	case v == 0:
		return 2
	case v < 3:
		return 3
	}
	return 4
}

// scaleClass tells which scale factors to store.
type scaleClass struct {
	code uint8
	from [parts]uint8 // The part from which each part gets its scale factor.
}

// scaleClasses contains the class for each pair of results of the function difference. In the class with the marker
// [smallest], all parts get the smaller number of the first and the last scale factors.
var scaleClasses = [5][5]scaleClass{
	{{0, [3]uint8{0, 1, 2}}, {3, [3]uint8{0, 1, 1}}, {3, [3]uint8{0, 1, 1}}, {3, [3]uint8{0, 2, 2}}, {0, [3]uint8{0, 1, 2}}},
	{{1, [3]uint8{0, 0, 2}}, {2, [3]uint8{0, 0, 0}}, {2, [3]uint8{0, 0, 0}}, {2, [3]uint8{smallest}}, {1, [3]uint8{0, 0, 2}}},
	{{2, [3]uint8{0, 0, 0}}, {2, [3]uint8{0, 0, 0}}, {2, [3]uint8{0, 0, 0}}, {2, [3]uint8{2, 2, 2}}, {1, [3]uint8{0, 0, 2}}},
	{{2, [3]uint8{1, 1, 1}}, {2, [3]uint8{1, 1, 1}}, {2, [3]uint8{1, 1, 1}}, {2, [3]uint8{2, 2, 2}}, {0, [3]uint8{0, 1, 2}}},
	{{0, [3]uint8{0, 1, 2}}, {3, [3]uint8{0, 1, 1}}, {3, [3]uint8{0, 1, 1}}, {3, [3]uint8{0, 2, 2}}, {0, [3]uint8{0, 1, 2}}},
}

// smallest is a marker in [scaleClasses].
const smallest = 0xFF

// selectScales selects the scale factors of a band. If the scale factors are almost equal, the band has fewer of them.
//
// Parameters:
//   - band: the band.
func (ch *encoderChannel) selectScales(band int) {
	var s [parts]uint8
	for part := range s {
		largest := int32(0)
		for i := range partSamples {
			v := ch.samples[part][i][band]
			largest = max(largest, v, -v)
		}
		s[part] = scaleFor(largest)
	}
	first := difference(int(s[0]) - int(s[1]))
	class := &scaleClasses[first][difference(int(s[1])-int(s[2]))]
	ch.codes[band] = class.code
	if class.from[0] == smallest {
		v := min(s[0], s[2])
		ch.scales[band] = [parts]uint8{v, v, v}
		return
	}
	for part, from := range class.from {
		ch.scales[band][part] = s[from]
	}
}

// scaleFor returns the scale factor for the largest sample of a part.
//
// Parameters:
//   - largest: the absolute value of the sample.
func scaleFor(largest int32) uint8 {
	if largest <= 1 {
		return 62 // The value 63 is not permitted.
	}
	// The position of the highest bit gives a number that is not too large.
	scale := (22-bits.Len32(uint32(largest)))*3 - 3
	if scale < 0 {
		return 0 // The sample is too large.
	}
	for largest <= scaleLimits[scale+1] {
		scale++
	}
	return uint8(scale)
}

// needs is a heap of the bands that can get more bits. The band that needs them most is the first element. An element
// contains the need, the channel and the band.
type needs []int32

// newNeed returns an element of [needs]. If two bands have the same need, the first band has priority.
//
// Parameters:
//   - need: the ratio between the signal and the noise in the band, which the bits must still give.
//   - channel, band: the position.
func newNeed(need, channel, band int) int32 { return int32(need*64 + 63 - channel*bands - band) }

// first returns the channel and the band of the first element.
func (n needs) first() (channel, band int) {
	index := 63 - int(n[0]&63)
	return index / bands, index % bands
}

// sink moves an element down to its correct position.
//
// Parameters:
//   - i: the index of the element. All other elements must be in the correct order.
func (n needs) sink(i int) {
	for {
		child := 2*i + 1
		if child >= len(n) {
			return
		}
		if child+1 < len(n) && n[child+1] > n[child] {
			child++
		}
		if n[i] >= n[child] {
			return
		}
		n[i], n[child] = n[child], n[i]
		i = child
	}
}

// allocate gives the bits of a frame to the bands. It starts with the bands that need them most.
//
// Parameters:
//   - channels: the channels.
//   - size: the number of bits in the frame.
func (e *encoder) allocate(channels []encoderChannel, size int) {
	var memory [maxChannels * bands]int32
	heap := needs(memory[:0])
	left := size - 8*HeaderSize
	for c := range channels {
		channels[c].allocation = [bands]uint8{}
		for band, types := range e.table {
			heap = append(heap, newNeed(maskRatios[band], c, band))
			left -= bits.Len(uint(len(types)))
		}
	}
	for i := len(heap)/2 - 1; i >= 0; i-- {
		heap.sink(i)
	}
	for len(heap) > 0 {
		c, band := heap.first()
		ch, types := &channels[c], e.table[band]
		n := int(ch.allocation[band])
		cost := partsBits(types[n])
		if n == 0 {
			cost += 2 + 6*scaleCounts[ch.codes[band]]
		} else {
			cost -= partsBits(types[n-1])
		}
		fits := cost <= left
		if fits {
			left -= cost
			ch.allocation[band]++
		}
		if fits && n+1 < len(types) {
			heap[0] = newNeed(maskRatios[band]-quantSNR[types[n]], c, band)
		} else {
			// The band is complete, or there is no space for a better type of quantization.
			heap[0] = heap[len(heap)-1]
			heap = heap[:len(heap)-1]
		}
		heap.sink(0)
	}
}

// partsBits returns the number of bits for the samples of a band in a frame.
//
// Parameters:
//   - kind: the type of quantization.
func partsBits(kind uint8) int {
	if n := quantBits[kind]; n > 0 {
		return parts * partSamples * n
	}
	return parts * partSamples / 3 * -quantBits[kind]
}

// write writes a frame.
//
// Parameters:
//   - w: the writer.
//   - channels: the channels.
func (e *encoder) write(w *bitio.Writer, channels []encoderChannel) {
	w.Bits(32, e.header.Encode())
	for band, types := range e.table {
		for c := range channels {
			w.Bits(bits.Len(uint(len(types))), uint32(channels[c].allocation[band]))
		}
	}
	// each calls a function for each band that is not empty.
	each := func(do func(ch *encoderChannel, band int)) {
		for band := range e.table {
			for c := range channels {
				if channels[c].allocation[band] != 0 {
					do(&channels[c], band)
				}
			}
		}
	}
	each(func(ch *encoderChannel, band int) { w.Bits(2, uint32(ch.codes[band])) })
	each(func(ch *encoderChannel, band int) {
		s := &ch.scales[band]
		w.Bits(6, uint32(s[0]))
		switch ch.codes[band] {
		case 0:
			w.Bits(12, uint32(s[1])<<6|uint32(s[2]))
		case 1, 3:
			w.Bits(6, uint32(s[2]))
		}
	})
	for i := 0; i < parts*partSamples; i += 3 {
		each(func(ch *encoderChannel, band int) {
			e.writeTriple(w, ch, band, i/partSamples, i%partSamples)
		})
	}
}

// writeTriple writes three samples of a band.
//
// Parameters:
//   - w: the writer.
//   - ch: the channel.
//   - band, part, i: the position of the first sample.
func (e *encoder) writeTriple(w *bitio.Writer, ch *encoderChannel, band, part, i int) {
	kind := e.table[band][ch.allocation[band]-1]
	steps, scale := int32(quantSteps[kind]), ch.scales[band][part]
	var q [3]uint32
	for j := range q {
		v := e.quantize(ch.samples[part][i+j][band], scale, steps)
		q[j] = uint32(max(min(v, steps-1), 0))
	}
	n := quantBits[kind]
	if n < 0 {
		// One number contains the three samples.
		w.Bits(-n, q[0]+uint32(steps)*(q[1]+uint32(steps)*q[2]))
		return
	}
	for _, v := range q {
		w.Bits(n, v)
	}
}
