// G.722 encoder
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

// Ported to Go from libavcodec/g722enc.c in FFmpeg 9.1.

package g722

import (
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/adpcm"
)

func init() {
	encoding := descriptor
	encoding.Options = []string{"b", "frame_size", "trellis"}
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: encoding, SampleFormats: []avutil.SampleFormat{avutil.SampleS16},
		Layouts: []avutil.ChannelLayout{avutil.DefaultLayout(1)}, SmallLastFrame: true, New: newEncoder,
	})
}

// These are the limits of the encoder.
const (
	usualFrameSize = 320 // This is 20 ms at 16 kHz, which is usual for telephones.
	mostFrameSize  = 32768
)

// lowLimits gives the largest difference for each code of the low band, for a scale of 1024.
var lowLimits = [29]int32{
	35, 72, 110, 150, 190, 233, 276, 323,
	370, 422, 473, 530, 587, 650, 714, 786,
	858, 940, 1023, 1121, 1219, 1339, 1458, 1612,
	1765, 1980, 2195, 2557, 2919,
}

// encoder converts frames to packets.
type encoder struct {
	parameters avcodec.Parameters
	low, high  band
	history    history

	lowSearch, highSearch *adpcm.Trellis[band] // They are nil if the encoder uses only the best code for each sample.

	// These are the samples and the codes of each band for the trellis search.
	lowSamples, highSamples []int16
	lowCodes, highCodes     []uint8
}

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - options: the options of the encoder.
func newEncoder(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
	e := &encoder{parameters: *frames}
	e.low, e.high = newBands()
	size := options.Int("frame_size", frames.FrameSize, 0, math.MaxInt32)
	if size == 0 {
		size = usualFrameSize
	}
	p := &e.parameters
	p.ID, p.Tag, p.FrameSize = ID, 0, min(max(size&^1, 2), mostFrameSize) // The size must be even.
	p.InitialPadding = filterDelay
	p.BitRate = int64(options.Int("b", 128_000, 0, math.MaxInt64)) // It has no effect, but some formats contain it.
	if level := options.Int("trellis", 0, math.MinInt32, math.MaxInt32); level != 0 {
		if level = min(max(level, 0), adpcm.MaxTrellis); level > 0 {
			e.lowSearch, e.highSearch = newSearch(level), newSearch(level)
		}
	}
	return e, nil
}

// newSearch makes the trellis search for one band.
//
// Parameters:
//   - level: the value of the option "trellis".
func newSearch(level int) *adpcm.Trellis[band] {
	t := adpcm.NewTrellis[band](level)
	t.Limit, t.Late = 1<<16, true
	return t
}

// Parameters returns the format of the packets.
func (e *encoder) Parameters() *avcodec.Parameters { return &e.parameters }

// Encode makes a packet from one frame.
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame == nil {
		return nil
	}
	var packet avcodec.Packet
	defer packet.Release()
	packet.Allocate((frame.Samples + 1) / 2)
	out, samples := packet.Data, avutil.View[int16](frame.Data[0])[:frame.Samples]
	pairs := len(samples) / 2
	if e.lowSearch != nil {
		e.encodeTrellis(out[:pairs], samples)
	} else {
		for i := range out[:pairs] {
			out[i] = e.encodePair(samples[2*i], samples[2*i+1])
		}
	}
	if len(samples)&1 != 0 {
		last := samples[len(samples)-1]
		out[pairs] = e.encodePair(last, last)
	}
	packet.SetAudioTimes(frame, e.parameters.InitialPadding)
	return emit(&packet)
}

// divide returns the samples of the low band and of the high band.
//
// Parameters:
//   - first, second: the next two samples.
func (e *encoder) divide(first, second int16) (low, high int32) {
	even, odd := e.history.filter(int32(first), int32(second))
	return (even + odd) >> 14, (even - odd) >> 14
}

// encodePair returns the byte for two samples.
//
// Parameters:
//   - first, second: the samples.
func (e *encoder) encodePair(first, second int16) byte {
	low, high := e.divide(first, second)
	highCode, lowCode := e.high.compressHigh(high), e.low.compressLow(low)
	e.high.updateHigh(e.high.highDifference(highCode), highCode)
	e.low.updateLow(lowCode >> 2)
	return byte(highCode<<6 | lowCode)
}

// compressHigh returns the best code for a sample of the high band.
//
// Parameters:
//   - sample: the sample.
func (b *band) compressHigh(sample int32) (code int) {
	difference := clip16(sample - b.prediction)
	if difference >= 0 {
		code = 2
	}
	if difference^difference>>31 < 141*b.scale>>8 {
		code++
	}
	return code
}

// compressLow returns the best code for a sample of the low band.
//
// Parameters:
//   - sample: the sample.
func (b *band) compressLow(sample int32) int {
	difference := clip16(sample - b.prediction)
	size := ((difference ^ difference>>31) + 1) << 10
	i := 0
	if size > lowLimits[8]*b.scale {
		i = 9 // This makes the search shorter.
	}
	for i < len(lowLimits) && size > lowLimits[i]*b.scale {
		i++
	}
	switch {
	case difference >= 0:
		return 61 - i
	case i < 2:
		return 63 - i
	}
	return 33 - i
}

// encodeTrellis writes the bytes for a frame with the trellis search. The bands are independent.
//
// Parameters:
//   - out: the memory for the bytes.
//   - samples: the samples.
func (e *encoder) encodeTrellis(out []byte, samples []int16) {
	count := len(out)
	e.lowSamples, e.highSamples = slices.Grow(e.lowSamples[:0], count)[:count], slices.Grow(e.highSamples[:0], count)[:count]
	e.lowCodes, e.highCodes = slices.Grow(e.lowCodes[:0], count)[:count], slices.Grow(e.highCodes[:0], count)[:count]
	for i := range out {
		low, high := e.divide(samples[2*i], samples[2*i+1])
		e.lowSamples[i], e.highSamples[i] = int16(low), int16(high)
	}
	e.low = e.lowSearch.Run(lowQuantizer{}, e.low, e.lowSamples, e.lowCodes)
	e.high = e.highSearch.Run(highQuantizer{}, e.high, e.highSamples, e.highCodes)
	for i := range out {
		out[i] = e.highCodes[i]<<6 | e.lowCodes[i]
	}
}

// lowQuantizer gives the possible codes for the low band.
type lowQuantizer struct{}

// Expand implements [adpcm.Quantizer].
func (lowQuantizer) Expand(t *adpcm.Trellis[band], n *adpcm.Node[band], sample int, wide bool) {
	// Only the high 4 bits of the code have an effect on the state. Thus the steps have a size of 4.
	best, distance := n.State.compressLow(int32(sample)), 0
	if wide {
		distance = 4
	}
	for code := best - distance; code <= min(best+distance, len(lowDifferences6)-1); code += 4 {
		if code < 0 {
			continue
		}
		decoded := clip15(n.State.scale*int32(lowDifferences6[code])>>10 + n.State.prediction)
		if next := t.Add(n, sample-int(decoded), uint8(code)); next != nil {
			next.State = n.State
			next.State.updateLow(code >> 2)
		}
	}
}

// highQuantizer gives the possible codes for the high band.
type highQuantizer struct{}

// Expand implements [adpcm.Quantizer]. There are only 4 codes, thus the function tries all of them.
func (highQuantizer) Expand(t *adpcm.Trellis[band], n *adpcm.Node[band], sample int, _ bool) {
	for code := range highDifferences {
		difference := n.State.highDifference(code)
		decoded := clip15(difference + n.State.prediction)
		if next := t.Add(n, sample-int(decoded), uint8(code)); next != nil {
			next.State = n.State
			next.State.updateHigh(difference, code)
		}
	}
}
