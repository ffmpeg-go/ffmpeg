// Musepack SV7 decoder
//
// Copyright (c) 2006 Konstantin Shishkov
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

// Ported to Go from libavcodec/mpc7.c in FFmpeg 9.1.

package musepack

import (
	"encoding/binary"
	"fmt"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	headerSize7    = 16
	packetHeader7  = 4  // The number of bytes before the bits of a frame.
	silentFrames7  = 32 // The number of frames without output after a change of the position.
	fewestSpare7   = 32 // A correct frame leaves less than this number of bits.
	newResolution7 = 4  // The symbol for a resolution that does not depend on the last one.
	newFactor7     = 8  // The symbol for a scale factor that does not depend on the last one.
)

// tables7 contains the codes of version 7.
type tables7 struct {
	reuse, factors, resolutions *bitio.VLC
	levels                      [len(levelCounts7)][2]*bitio.VLC
}

// codes7 returns the codes of version 7. The first call makes them.
var codes7 = sync.OnceValue(func() *tables7 {
	t := &tables7{
		reuse: codesOf(reuseCodes7[:], 0), factors: codesOf(factorCodes7[:], -7), resolutions: codesOf(resolutionCodes7[:], -5),
	}
	pairs := levelCodes7[:]
	for i, count := range levelCounts7 {
		for j := range 2 {
			t.levels[i][j] = codesOf(pairs[:2*count], levelOffsets7[i])
			pairs = pairs[2*count:]
		}
	}
	return t
})

// decoder7 decodes version 7.
type decoder7 struct {
	common
	codes       *tables7
	bits        bitio.Reader
	data        []byte        // The bits of a frame in the correct order.
	lastFactors [2][bands]int // The last scale factor of each band in the last frame that had one.
	lastSize    int           // The number of samples in the last frame of the stream.
	skip        int           // The number of frames that must not be in the output.
}

// newDecoder7 makes a decoder for version 7.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: not used.
func newDecoder7(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	if stream.Layout.Channels != 2 {
		return nil, fmt.Errorf("Musepack SV7: %w", audiodec.ErrChannels)
	}
	if len(stream.Extradata) < headerSize7 {
		return nil, audiodec.ErrHeader
	}
	d := &decoder7{common: newCommon(stream), codes: codes7()}
	d.Stream.Layout = avutil.DefaultLayout(2)
	r := bitio.NewReader(swapWords(nil, stream.Extradata[:headerSize7]))
	r.Skip(1) // Intensity stereo, which no encoder uses.
	d.hasMidSide = r.Flag()
	d.lastBand = int(r.Bits(6))
	r.Skip(89)
	d.lastSize = int(r.Bits(11))
	if d.lastBand >= bands || d.lastSize > frameSamples {
		return nil, audiodec.ErrHeader
	}
	return d, nil
}

// swapWords changes the order of the bytes in each 32-bit word.
//
// Parameters:
//   - dst: the function appends the result to this slice.
//   - src: the words.
func swapWords(dst, src []byte) []byte {
	for ; len(src) >= 4; src = src[4:] {
		dst = binary.BigEndian.AppendUint32(dst, binary.LittleEndian.Uint32(src))
	}
	return dst
}

// Flush implements [avcodec.Flusher].
func (d *decoder7) Flush() {
	d.lastFactors = [2][bands]int{}
	d.skip = silentFrames7
}

// Decode implements [avcodec.Decoder].
func (d *decoder7) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.decode))
}

// decode decodes a packet.
//
// Parameters:
//   - data: the packet.
func (d *decoder7) decode(data []byte) error {
	if len(data) < packetHeader7 {
		return audiodec.ErrPacket
	}
	skip, isLast := int(data[0]), data[1] != 0
	d.data = swapWords(d.data[:0], data[packetHeader7:])
	d.bits = bitio.NewReader(d.data)
	d.bits.Skip(skip)
	count, ok := d.readResolutions()
	if !ok {
		return audiodec.ErrPacket
	}
	d.readFactors(count)
	for i := range bands {
		for channel := range d.channels {
			d.readLevels(d.channels[channel][i].resolution, &d.levels[channel][i])
		}
	}
	f := d.makeFrame(count)
	switch spare := d.bits.Left(); {
	case isLast:
		f.Samples = d.lastSize
		for i := range f.Data {
			f.Data[i] = f.Data[i][:2*d.lastSize]
		}
	case spare < 0 || spare >= fewestSpare7:
		d.Discard()
		return audiodec.ErrPacket
	}
	if d.skip > 0 {
		d.skip--
		d.Discard()
	}
	return nil
}

// readResolutions reads the resolution of each band. The result is the number of bands up to the last one that is not silent.
func (d *decoder7) readResolutions() (count int, ok bool) {
	r := &d.bits
	for i := range d.lastBand + 1 {
		for channel := range d.channels {
			b, change := &d.channels[channel][i], int32(newResolution7)
			if i > 0 {
				change = r.VLC(d.codes.resolutions)
			}
			if change == newResolution7 {
				b.resolution = int(r.Bits(4))
			} else {
				b.resolution = d.channels[channel][i-1].resolution + int(change)
			}
			if b.resolution < noiseResolution || b.resolution+1 >= len(stepSizes) {
				return 0, false
			}
		}
		d.midSide[i] = false
		if !d.isSilent(i) {
			count = i + 1
			d.midSide[i] = d.hasMidSide && r.Flag()
		}
	}
	return count, true
}

// readFactors reads the scale factors.
//
// Parameters:
//   - count: the number of bands.
func (d *decoder7) readFactors(count int) {
	r := &d.bits
	for i := range count {
		for channel := range d.channels {
			if b := &d.channels[channel][i]; b.resolution != 0 {
				b.reuse = int(r.VLC(d.codes.reuse))
			}
		}
	}
	for i := range count {
		for channel := range d.channels {
			b, last := &d.channels[channel][i], &d.lastFactors[channel][i]
			if b.resolution == 0 {
				continue
			}
			f := &b.factors
			f[0] = d.readFactor(*last)
			f[1], f[2] = f[0], f[0]
			// The bits tell if factor 1 is equal to factor 0, and if factor 2 is equal to factor 1.
			if b.reuse&2 == 0 {
				f[1] = d.readFactor(f[0])
				f[2] = f[1]
			}
			if b.reuse&1 == 0 {
				f[2] = d.readFactor(f[1])
			}
			*last = f[2]
		}
	}
}

// readFactor reads the index of one scale factor.
//
// Parameters:
//   - last: the index of the scale factor before.
func (d *decoder7) readFactor(last int) int {
	change := d.bits.VLC(d.codes.factors)
	if change == newFactor7 {
		return int(d.bits.Bits(6))
	}
	return last + int(change)
}

// readLevels reads the levels of one band.
//
// Parameters:
//   - resolution: the resolution of the band.
//   - levels: the function writes the levels here.
func (d *decoder7) readLevels(resolution int, levels *[bandSamples]int32) {
	r := &d.bits
	switch {
	case resolution == 0:
	case resolution == noiseResolution:
		d.addNoise(levels)
	case resolution > len(d.codes.levels):
		n := resolution - 1
		for i := range levels {
			levels[i] = int32(r.Bits(n)) - (1<<(n-1) - 1)
		}
	default:
		table := d.codes.levels[resolution-1][r.Bit()]
		switch resolution {
		case 1:
			for i := 0; i < len(levels); i += 3 {
				v := r.VLC(table)
				levels[i], levels[i+1], levels[i+2] = v%3-1, v/3%3-1, v/9-1
			}
		case 2:
			for i := 0; i < len(levels); i += 2 {
				v := r.VLC(table)
				levels[i], levels[i+1] = v%5-2, v/5-2
			}
		default:
			for i := range levels {
				levels[i] = r.VLC(table)
			}
		}
	}
}
