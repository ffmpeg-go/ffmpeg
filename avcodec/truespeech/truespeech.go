// DSP Group TrueSpeech compatible decoder
// Copyright (c) 2005 Konstantin Shishkov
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

// Ported to Go from libavcodec/truespeech.c in FFmpeg 9.1.

// Package truespeech contains the decoder for DSP Group TrueSpeech, a speech codec that old versions of Windows include.
//
// A frame has 32 bytes for 240 samples in four subframes. The excitation of a subframe is a part of the excitation before it,
// together with seven pulses. Three filters with eight coefficients then make the sound.
package truespeech

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	blockSize    = 32
	frameSamples = 240
	subframe     = 60
	subframes    = 4
	order        = 8
	longestLag   = 146
	pulseCount   = 7
	noLag        = 127 // The code for a subframe without excitation from the past.
	limit        = 0x7ffe
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "truespeech", LongName: "DSP Group TrueSpeech", New: newDecoder})
}

// filter has the coefficients of a filter, or its last results.
type filter [order]int16

// push adds a result. The newest result comes first.
//
// Parameters:
//   - v: the result.
func (f *filter) push(v int16) {
	copy(f[1:], f[:order-1])
	f[0] = v
}

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base

	excitation     [longestLag]int32 // The last samples of the excitation.
	lpc, last      filter            // The coefficients of this frame and of the last frame.
	speech         filter            // The state of the filter that makes the speech.
	zeros, poles   filter            // The state of the filters after it.
	tiltReflection int32
}

// fields contains the values in the data of a frame.
type fields struct {
	spectrum       [order]uint32
	isInterpolated bool
	coarseLags     [2]uint32
	lags           [subframes]uint32
	volumes        [subframes]uint32
	positions      [subframes]uint32
	values         [subframes]uint32
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleS16)}
	if d.Channels() != 1 {
		return nil, fmt.Errorf("TrueSpeech with %d channels is not supported: %w", d.Channels(), audiodec.ErrChannels)
	}
	d.Stream.Layout = avutil.Mono
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.decode))
}

// decode decodes a packet.
//
// Parameters:
//   - data: the packet. The decoder ignores the bytes after its last complete frame.
func (d *decoder) decode(data []byte) error {
	count := len(data) / blockSize
	if count == 0 {
		return audiodec.ErrPacket
	}
	samples := audiodec.Planes[int16](d.NewFrame(count * frameSamples))[0]
	for i := range count {
		f := readFields((*[blockSize]byte)(data[i*blockSize:]))
		d.setFilter(&f)
		filters := d.interpolate(f.isInterpolated)
		for j := range subframes {
			out := (*[subframe]int16)(samples[(i*subframes+j)*subframe:])
			f.placePulses(out, j)
			d.excite(out, &f, j)
			d.synthesize(out, &filters[j])
		}
		d.last = d.lpc
	}
	return nil
}

// readFields reads the values of a frame.
//
// Parameters:
//   - data: the bytes. They are 32-bit numbers, and the lowest byte comes first.
func readFields(data *[blockSize]byte) (f fields) {
	var words [blockSize]byte
	for i := 0; i < blockSize; i += 4 {
		binary.BigEndian.PutUint32(words[i:], binary.LittleEndian.Uint32(data[i:]))
	}
	r := bitio.NewReader(words[:])
	for i := order - 1; i >= 0; i-- {
		f.spectrum[i] = r.Bits(spectrumBits[i])
	}
	f.isInterpolated = r.Flag()
	f.coarseLags[0] = r.Bits(4) << 4
	for i := subframes - 1; i >= 0; i-- {
		f.lags[i] = r.Bits(7)
	}
	f.coarseLags[1] = r.Bits(4)
	f.values[1] = r.Bits(14)
	f.values[0] = r.Bits(14)
	f.coarseLags[1] |= r.Bits(4) << 4
	f.values[3] = r.Bits(14)
	f.values[2] = r.Bits(14)
	for i := range subframes {
		f.coarseLags[0] |= r.Bit() << i
		f.positions[i] = r.Bits(27)
		f.volumes[i] = r.Bits(4)
	}
	return f
}

// setFilter calculates the coefficients of the frame.
//
// Parameters:
//   - f: the values of the frame.
func (d *decoder) setFilter(f *fields) {
	for i := range order {
		reflection := int32(spectrumCodes[i][f.spectrum[i]])
		if i == 0 {
			d.tiltReflection = reflection
		}
		before := d.lpc
		for j := range i {
			d.lpc[j] += int16((int32(before[i-j-1])*reflection + 0x4000) >> 15)
		}
		d.lpc[i] = int16((8 - reflection) >> 3)
	}
	for i, v := range d.lpc {
		d.lpc[i] = int16(int32(v) * int32(bandwidth994[i]) >> 15)
	}
}

// interpolate returns the coefficients of each subframe.
//
// Parameters:
//   - isInterpolated: the coefficients change slowly from those of the last frame. If not, they change in the middle.
func (d *decoder) interpolate(isInterpolated bool) [subframes]filter {
	first, second := d.last, d.last
	if isInterpolated {
		for i := range order {
			a, b := int32(d.lpc[i]), int32(d.last[i])
			first[i] = int16((a*21846 + b*10923 + 16384) >> 15)
			second[i] = int16((a*10923 + b*21846 + 16384) >> 15)
		}
	}
	return [subframes]filter{first, second, d.lpc, d.lpc}
}

// placePulses makes the pulses of a subframe. Three pulses are in its first half and four pulses are in its second half.
//
// Parameters:
//   - dst: the subframe.
//   - i: the index of the subframe.
func (f *fields) placePulses(dst *[subframe]int16, i int) {
	clear(dst[:])
	scales := (*[4]int16)(pulseScales[f.volumes[i]*4:])
	first := 0 // The index of the next pulse. An incorrect code can place too few pulses in the first half.
	place := func(dst []int16, code uint32, count int) {
		for at := 0; at < len(dst) && count > 0; at++ {
			if t := pulseCombinations[(4-count)*len(dst)+at]; code >= t {
				code -= t
				continue
			}
			dst[at] = scales[f.values[i]>>(2*(pulseCount-1-first))&3]
			first++
			count--
		}
	}
	const half = subframe / 2
	place(dst[:half], f.positions[i]>>15, 3)
	place(dst[half:], f.positions[i]&0x7fff, 4)
}

// excite adds the excitation from the past to the pulses.
//
// Parameters:
//   - out: the pulses. The function replaces them with the excitation.
//   - f: the values of the frame.
//   - i: the index of the subframe.
func (d *decoder) excite(out *[subframe]int16, f *fields, i int) {
	var past [subframe]int16
	if code := int(f.lags[i]); code != noLag {
		var signal [longestLag + subframe]int16
		for j, v := range &d.excitation {
			signal[j] = int16(v)
		}
		lag := min(code/25+int(f.coarseLags[i>>1])+18, longestLag-1)
		weights := (*[2]int16)(lagWeights[code%25*2:])
		for j := range past {
			at := longestLag - 1 - lag + j
			v := int16((int32(signal[at])*int32(weights[0]) + int32(signal[at+1])*int32(weights[1]) + 0x2000) >> 14)
			past[j], signal[longestLag+j] = v, v
		}
	}
	copy(d.excitation[:], d.excitation[subframe:])
	for j, v := range past {
		d.excitation[longestLag-subframe+j] = int32(out[j]) + int32(v) - int32(v>>3)
		out[j] += v
	}
}

// synthesize applies the filters to the excitation.
//
// Parameters:
//   - out: the excitation. The function replaces it with the sound.
//   - lpc: the coefficients.
func (d *decoder) synthesize(out *[subframe]int16, lpc *filter) {
	var zeros, poles [order]int32
	for i, v := range lpc {
		zeros[i] = int32(bandwidth35[i]) * int32(v) >> 15
		poles[i] = int32(bandwidth48[i]) * int32(v) >> 15
	}
	tilt := d.tiltReflection - d.tiltReflection>>2
	for i, v := range out {
		sum := int32(0x800)
		for k, s := range &d.speech {
			sum += int32(s) * int32(lpc[k])
		}
		speech := int16(min(max(int32(v)+sum>>12, -limit), limit))
		d.speech.push(speech)

		sum = 0
		for k, s := range &d.zeros {
			sum += int32(s) * zeros[k]
		}
		d.zeros.push(speech)

		sum = int32(speech+int16(-sum>>12)) << 12
		for k, s := range &d.poles {
			sum += int32(s) * poles[k]
		}
		d.poles.push(int16(min(max((sum+0x800)>>12, -limit), limit)))

		sum += int32(d.poles[1]) * tilt >> 4
		sum -= sum >> 3
		out[i] = int16(min(max((sum+0x800)>>12, -limit), limit))
	}
}
