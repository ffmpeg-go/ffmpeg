// QDM2 compatible decoder
//
// Copyright (c) 2003 Ewald Snel
// Copyright (c) 2005 Benjamin Larsson
// Copyright (c) 2005 Alex Beregszaszi
// Copyright (c) 2005 Roberto Togni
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

// Ported to Go from libavcodec/qdm2.c and libavcodec/qdm2_tablegen.h in FFmpeg 9.1.

package qdesign

import (
	"math"
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	parts2         = 16 // The number of parts of a frame. Each part has one transform.
	mostPackets2   = 16
	synthesisBands = 32
	partBlocks     = 8 // The number of blocks of the synthesis filter in a part.
	mostSamples2   = 1152
	mostPart2      = 512 // The largest number of samples for each channel in a part.

	softLimit = 27600 // Samples above this value are not linear.
	hardLimit = 35716 // Samples above this value have the largest value.
)

// These are types of the packets in a frame.
const (
	firstFrameType   = 2
	lastFrameType    = 7
	gridPacket       = 9
	firstGridPacket  = 10
	lowBandPacket    = 11
	highBandPacket   = 12
	exponentPacket   = 13 // Numbers with 6 bits.
	exponentPacket2  = 14 // Variable-length codes.
	firstTonePacket  = 16
	secondTonePacket = 32 // From this type, tones use the second table for the levels.
	lastTonePacket   = 47
	extendedType     = 0x7f
)

// tables2 contains the codes of version 2.
type tables2 struct {
	levels, changes, runs                             *codeTable
	amplitudes, smallAmplitudes, stereoLevels, phases *codeTable
	fine, middle, high                                *codeTable
	direct, deltas                                    *codeTable
	tones                                             [len(toneCounts)]*codeTable
}

// codes2 returns the codes of version 2. The first call makes them.
var codes2 = sync.OnceValue(func() *tables2 {
	t := &tables2{
		levels: newCodes(levelCodes[:], 8), changes: newCodes(changeCodes[:], 8), runs: newCodes(runCodes[:], 5),
		amplitudes: newCodes(amplitudeCodes[:], 8), smallAmplitudes: newCodes(smallAmplitudeCodes[:], 8),
		stereoLevels: newCodes(stereoLevelCodes[:], 6), phases: newCodes(phaseCodes[:], 6),
		fine: newCodes(fineCodes[:], 8), middle: newCodes(middleCodes[:], 8), high: newCodes(highCodes[:], 8),
		direct: newCodes(directCodes[:], 6), deltas: newCodes(deltaCodes[:], 5),
	}
	pairs := toneCodes[:]
	for i, n := range toneCounts {
		t.tones[i] = newCodes(pairs[:n], 8)
		pairs = pairs[n:]
	}
	return t
})

// softLimits contains the output for the values from softLimit to hardLimit.
var softLimits = func() (t [hardLimit - softLimit + 1]int16) {
	const room = softLimit - 32767
	delta := float32(-1.0 / float64(room))
	for i := range t {
		t[i] = int16(softLimit - int(libm.Sin(float64(float32(i)*delta))*room))
	}
	return t
}()

// packet2 is a part of the data of a frame.
type packet2 struct {
	kind, size int
	data       []byte // The data. It can continue after the end of the packet.
}

// source returns the reader for the data of a packet. The result is false if the size is not correct.
func (p *packet2) source() (source, bool) { return newSource(p.data, max(p.size, 0)), p.size >= 0 }

// readPacket reads the start of a packet.
//
// Parameters:
//   - r: the bits.
//   - data: the data that the reader uses.
func readPacket(r *source, data []byte) (p packet2) {
	if p.kind = r.bits(8); p.kind == 0 {
		return p
	}
	p.size = r.bits(8)
	if p.kind&0x80 != 0 {
		p.size = p.size<<8 | r.bits(8)
		p.kind &= 0x7f
	}
	if p.kind == extendedType {
		p.kind |= r.bits(8) << 8
	}
	p.data = data[min(r.Position()/8, len(data)):]
	return p
}

// decoder2 decodes version 2.
type decoder2 struct {
	audiodec.Base
	header
	codes     *tables2
	transform *tx.Transform[float32]
	filter    *mpegaudio.Synthesis[float32, float32]

	partSize   int  // The number of samples for each channel in a part.
	timeShift  int  // The logarithm of the number of samples between two tones is this number minus the duration.
	quality    int  // The part of the frequencies that the tones use: 0 is 25%, 1 is 50% and 2 is 100%.
	toneLimit  int  // The number of frequencies that a tone can have.
	method     int  // The index in methods.
	grid       int  // The index in the tables for the level grid.
	bands      int  // The number of frequency bands.
	isType23   bool // The type of the frame is 2 or 3. This selects some tables.
	hasBands   bool // A frame had data for the frequency bands.
	tones      toneState
	bandLevels bandState

	spectra  [2][mostPart2 + 2]float32 // Pairs with the two parts of a complex number.
	times    [mostPart2]float32
	filtered [mostSamples2]float32
	output   [2][2 * mostPart2]float32 // The samples of a part, and the start of the samples of the next one.
}

// newDecoder2 makes a decoder for version 2.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: not used.
func newDecoder2(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	h, err := readHeader(stream.Extradata, "QDM2")
	if err != nil {
		return nil, err
	}
	d := &decoder2{
		Base: h.base(stream), header: h, codes: codes2(), filter: mpegaudio.NewFloatSynthesis(), partSize: h.groupSize / parts2,
		timeShift: bits.Len(uint(max(h.groupSize, 0))) - 1, quality: bits.Len(uint(h.spectrumSize)) - 7,
	}
	if h.blockSize <= 1 || d.partSize < 1 || d.partSize > mostPart2 {
		return nil, audiodec.ErrHeader
	}
	if d.partSize*4>>d.quality > mostSamples2 {
		return nil, avutil.ErrUnsupported
	}
	d.toneLimit = 255 >> (2 - d.quality)
	d.bands = min(8<<d.quality, 30)
	usual := [3][2]int{{40, 48}, {56, 72}, {80, 100}}[d.quality][h.channels-1]
	for _, factor := range [...]int{1000, 1440, 1760, 2240} {
		if usual*factor < h.bitRate {
			d.method++
		}
	}
	switch {
	case h.bitRate >= 16000:
		d.grid = 2
	case h.bitRate > 8000:
		d.grid = 1
	}
	d.transform, err = tx.New[float32](tx.RDFT, 2*h.spectrumSize, true, 0.5, 0)
	return d, err
}

// Decode implements [avcodec.Decoder].
func (d *decoder2) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.decode)
}

// decode decodes one frame.
//
// Parameters: refer to [audiodec.FrameFunc].
func (d *decoder2) decode(data []byte) (used int, err error) {
	if len(data) < d.blockSize {
		return 0, audiodec.ErrPacket
	}
	samples := audiodec.Planes[int16](d.NewFrame(parts2 * d.partSize))[0]
	var tonePackets []packet2
	for part := range parts2 {
		for channel := range d.channels {
			output := d.output[channel][:2*d.partSize]
			copy(output, output[d.partSize:])
			clear(output[d.partSize:])
		}
		ok := true
		switch part {
		case 0:
			tonePackets, ok = d.readFrame(data)
		case 2: // The first parts use the tones of the last frame.
			ok = d.readTones(tonePackets)
		}
		if !ok {
			d.Discard()
			return 0, audiodec.ErrPacket
		}
		d.synthesizeTones(part)
		if d.hasBands {
			d.synthesizeBands(part)
		}
		for channel := range d.channels {
			for i, v := range d.output[channel][:d.partSize] {
				samples[i*d.channels+channel] = limitSample(v)
			}
		}
		samples = samples[d.channels*d.partSize:]
	}
	return d.blockSize, nil
}

// limitSample converts a sample. It makes large samples smaller, so that the sound is better than with a hard limit.
//
// Parameters:
//   - v: the sample.
func limitSample(v float32) int16 {
	switch {
	case !(v >= math.MinInt32 && v < -math.MinInt32): // The processor converts these numbers to the smallest integer.
		return -32767
	case v >= hardLimit+1:
		return 32767
	case v <= -hardLimit-1:
		return -32767
	case v >= softLimit+1:
		return softLimits[int(v)-softLimit]
	case v <= -softLimit-1:
		return -softLimits[-int(v)-softLimit]
	}
	return int16(v)
}

// readFrame reads the data for the frequency bands from a frame. The result contains the packets with the tones.
//
// Parameters:
//   - data: the frame. More data can follow.
func (d *decoder2) readFrame(data []byte) (tonePackets []packet2, ok bool) {
	d.bandLevels.startFrame(d)
	r := newSource(data, d.blockSize)
	frame := readPacket(&r, data)
	if frame.kind < firstFrameType || frame.kind > lastFrameType {
		return nil, false
	}
	d.isType23 = frame.kind <= 3
	remaining := d.blockSize - r.Position()/8
	r = newSource(frame.data, frame.size)
	if frame.kind == 2 || frame.kind == 4 || frame.kind == 5 {
		sum := 257 * r.bits(8)
		sum += 2 * r.bits(8)
		for _, v := range data[:d.blockSize] {
			sum -= int(v)
		}
		if sum&0xffff != 0 {
			return nil, false
		}
	}
	for i := range d.tones.exponents {
		d.tones.exponents[i] = max(d.tones.exponents[i]-1, 0)
	}

	var bandPackets [highBandPacket + 1]*packet2
	hasBands := false
	next := 0
	for i := 0; remaining > 0; i++ {
		if i >= mostPackets2 {
			return nil, false
		}
		if i > 0 {
			if next >= frame.size {
				break
			}
			r = newSource(frame.data, frame.size)
			r.Skip(8 * next)
		}
		p := readPacket(&r, frame.data)
		next = p.size + r.Position()/8
		if p.kind == 0 {
			break
		}
		size := p.size + 2
		if p.size > 0xff {
			size++
		}
		if size > remaining {
			if p.kind < firstGridPacket || p.kind > highBandPacket {
				break
			}
			p.size += remaining - size
		}
		remaining -= size
		switch {
		case p.kind == 8, p.kind == 15:
			return nil, false // The meaning of these packets is not known.
		case p.kind >= gridPacket && p.kind <= highBandPacket:
			hasBands = true
			if bandPackets[p.kind] == nil {
				bandPackets[p.kind] = &p
			}
		case p.kind == exponentPacket:
			d.tones.readExponents(&r)
		case p.kind == exponentPacket2:
			for j := range d.tones.exponents {
				d.tones.exponents[j] = r.code(d.codes.smallAmplitudes)
			}
		case p.kind >= firstTonePacket && p.kind <= lastTonePacket && notTones[p.kind-firstTonePacket] == 0:
			tonePackets = append(tonePackets, p)
		}
	}
	if hasBands || d.hasBands {
		if !d.readBands(bandPackets[gridPacket:]) {
			return nil, false
		}
		d.hasBands = true
	}
	return tonePackets, true
}

// synthesizeBands adds the samples of the frequency bands to the output.
//
// Parameters:
//   - part: the index of the part.
func (d *decoder2) synthesizeBands(part int) {
	const volume = 1 << 23
	step := 4 >> d.quality
	for channel := range d.channels {
		blocks := d.bandLevels.samples[channel][partBlocks*part:][:partBlocks]
		for i := range blocks {
			clear(blocks[i][d.bands:])
		}
		d.filter.Synthesize(channel, d.filtered[:partBlocks*synthesisBands], blocks)
		output := d.output[channel][:d.partSize]
		for i := range output {
			output[i] += float32(volume * d.filtered[step*i])
		}
	}
}
