// Musepack SV8 decoder
//
// Copyright (c) 2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/mpc8.c and libavcodec/mpc8data.h in FFmpeg 9.1.

package musepack

import (
	"fmt"
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	bandWrap8       = 33 // The number of bands is a number modulo this value.
	resolutionWrap8 = 17
	longFactor8     = 64 // The symbol that shows that the difference to the last frame has more bits.
	longNextFactor8 = 31 // The same symbol for the other scale factors of a frame.
	highResolution8 = 9  // From this resolution, the low bits of the levels have no code.
	halfBand        = bandSamples / 2
)

// sampleRates8 contains the sample rate for each number in the header.
var sampleRates8 = [...]int{44100, 48000, 37800, 32000}

// largeLevels8 contains the limit from which the levels before a level are large, for each resolution.
var largeLevels8 = [...]int32{0, 0, 3, 0, 0, 1, 3, 4, 8}

// tables8 contains the codes of version 8. The meaning of the first index is in data.go.
type tables8 struct {
	bands, ones, high                           *bitio.VLC
	reuse, factors, resolutions, triples, pairs [2]*bitio.VLC
	levels                                      [2][4]*bitio.VLC
}

// codes8 returns the codes of version 8. The first call makes them.
var codes8 = sync.OnceValue(func() *tables8 {
	// next makes a table from the next symbols of a list. The longest codes come first.
	next := func(counts *[16]int, symbols *[]uint8, offset int32) *bitio.VLC {
		var lengths []int8
		for i := len(counts) - 1; i >= 0; i-- {
			for range counts[i] {
				lengths = append(lengths, int8(i+1))
			}
		}
		t := codesFrom(lengths, (*symbols)[:len(lengths)], offset)
		*symbols = (*symbols)[len(lengths):]
		return t
	}
	bandSymbols, reuse, factors := bandSymbols8[:], reuseSymbols8[:], factorSymbols8[:]
	resolutions, levels := resolutionSymbols8[:], levelSymbols8[:]
	t := &tables8{
		bands: next(&bandCounts8, &bandSymbols, 0), ones: next(&onesCounts8, &levels, 0), high: next(&highCounts8, &levels, 0),
	}
	for i := range 2 {
		t.reuse[i] = next(&reuseCounts8[i], &reuse, 0)
		t.factors[i] = next(&factorCounts8[i], &factors, 0)
		t.resolutions[i] = next(&resolutionCounts8[i], &resolutions, 0)
		t.triples[i] = next(&tripleCounts8[i], &levels, 0)
		t.pairs[i] = next(&pairCounts8[i], &levels, int32(-48-16*i))
		for j := range t.levels[i] {
			t.levels[i][j] = next(&levelCounts8[i][j], &levels, 1-8<<j)
		}
	}
	return t
})

// combinations contains the number of ways to select k+1 of n items, with the indices k and n.
var combinations = func() (c [16][bands + 1]uint32) {
	for n := 1; n <= bands; n++ {
		c[0][n] = uint32(n)
		for k := 1; k < len(c); k++ {
			c[k][n] = c[k][n-1] + c[k-1][n-1]
		}
	}
	return c
}()

// decoder8 decodes version 8. A packet contains several frames, and a frame can start at each bit.
type decoder8 struct {
	common
	codes       *tables8
	bits        bitio.Reader
	frames      int            // The number of frames in a packet.
	frame       int            // The index of the next frame in the packet.
	usedBits    int            // The number of bits that the last frame used.
	count       int            // The number of bands in the last frame.
	isFirstTime [2][bands]bool // The next scale factor of the band does not depend on the last one.
}

// newDecoder8 makes a decoder for version 8.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: not used.
func newDecoder8(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	if len(stream.Extradata) < 2 {
		return nil, audiodec.ErrHeader
	}
	d := &decoder8{common: newCommon(stream), codes: codes8()}
	r := bitio.NewReader(stream.Extradata[:2])
	rate := int(r.Bits(3))
	d.lastBand = int(r.Bits(5)) + 1
	channels := int(r.Bits(4)) + 1
	d.hasMidSide = r.Flag()
	d.frames = 1 << (2 * r.Bits(3))
	if rate >= len(sampleRates8) || d.lastBand >= bands {
		return nil, audiodec.ErrHeader
	}
	if channels > 2 {
		return nil, fmt.Errorf("Musepack SV8 with %d channels: %w", channels, avutil.ErrUnsupported)
	}
	d.Stream.SampleRate, d.Stream.Layout = sampleRates8[rate], avutil.DefaultLayout(channels)
	return d, nil
}

// Flush implements [avcodec.Flusher].
func (d *decoder8) Flush() { d.frame = 0 }

// Decode implements [avcodec.Decoder].
func (d *decoder8) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.decode)
}

// decode decodes one frame.
//
// Parameters: refer to [audiodec.FrameFunc].
func (d *decoder8) decode(data []byte) (used int, err error) {
	d.bits = bitio.NewReader(data)
	r := &d.bits
	if d.frame == 0 {
		d.usedBits = 0
	}
	r.Skip(d.usedBits & 7)
	var count int
	if d.frame == 0 {
		count = int(d.readNumber(1, d.lastBand+2))
	} else if count = d.count + int(r.VLC(d.codes.bands)); count > bands {
		count -= bandWrap8
	}
	if r.Left() < 0 {
		return len(data), nil
	}
	if count > d.lastBand+1 {
		return 0, audiodec.ErrPacket
	}
	d.count = count
	d.readBands(count)
	d.readFactors(count)
	for i := range count {
		for channel := range d.channels {
			d.readLevels(d.channels[channel][i].resolution, &d.levels[channel][i])
		}
	}
	d.makeFrame(count)

	d.frame++
	if d.frame >= d.frames {
		d.frame = 0
	}
	d.usedBits = r.Position()
	if left := r.Left(); left < 0 || d.frame == 0 && left < 8 {
		d.usedBits = 8 * len(data)
	}
	if d.frame == 0 {
		return len(data), nil
	}
	return d.usedBits >> 3, nil
}

// readNumber reads a number that is less than the number of ways to select k of n items.
//
// Parameters:
//   - k, n: the numbers of items. If n is less than k, the result is zero.
func (d *decoder8) readNumber(k, n int) uint32 {
	limit := combinations[k-1][n]
	if limit <= 1 {
		return 0
	}
	length := bits.Len32(limit - 1)
	unused := uint32(1)<<length - limit
	if k == len(combinations) && n == bands {
		unused = 0 // The table of FFmpeg contains this value, which is not correct.
	}
	// The first numbers use one bit less.
	v := d.bits.Bits(length - 1)
	if v >= unused {
		v = v<<1 | d.bits.Bits(1) - unused
	}
	return v
}

// readMask reads which items a frame selects.
//
// Parameters:
//   - size: the number of items.
//   - count: the number of items that the frame selects.
func (d *decoder8) readMask(size, count int) (mask uint32) {
	if k := min(count, size-count); k > 0 {
		n := size
		for v := d.readNumber(k, n); k > 0; {
			n--
			if limit := combinations[k-1][n]; v >= limit {
				mask |= 1 << n
				v -= limit
				k--
			}
		}
	}
	if 2*count > size {
		mask = ^mask // The frame contains the smaller part.
	}
	return mask
}

// readBands reads the resolution and the type of each band.
//
// Parameters:
//   - count: the number of bands in the frame.
func (d *decoder8) readBands(count int) {
	r := &d.bits
	var last [2]int
	active := 0
	for i := count - 1; i >= 0; i-- {
		for channel := range d.channels {
			table := 0
			if last[channel] > 2 {
				table = 1
			}
			v := last[channel] + int(r.VLC(d.codes.resolutions[table]))
			if v > resolutionWrap8-2 {
				v -= resolutionWrap8
			}
			last[channel], d.channels[channel][i].resolution = v, v
		}
		if !d.isSilent(i) {
			active++
		}
	}
	if count == 0 || !d.hasMidSide {
		return
	}
	selected := int(d.readNumber(1, active+1))
	mask := d.readMask(active, selected)
	for i := count - 1; i >= 0; i-- {
		if !d.isSilent(i) {
			d.midSide[i] = mask&1 != 0
			mask >>= 1
		}
	}
}

// readFactors reads the scale factors.
//
// Parameters:
//   - count: the number of bands in the frame.
func (d *decoder8) readFactors(count int) {
	r := &d.bits
	if d.frame == 0 {
		for i := range bands {
			d.isFirstTime[0][i], d.isFirstTime[1][i] = true, true
		}
	}
	for i := range count {
		left, right := &d.channels[0][i], &d.channels[1][i]
		switch {
		case left.resolution != 0 && right.resolution != 0:
			v := int(r.VLC(d.codes.reuse[1]))
			left.reuse, right.reuse = v>>2, v&3
		case left.resolution != 0:
			left.reuse = int(r.VLC(d.codes.reuse[0]))
		case right.resolution != 0:
			right.reuse = int(r.VLC(d.codes.reuse[0]))
		}
	}
	for i := range count {
		for channel := range d.channels {
			b, isFirst := &d.channels[channel][i], &d.isFirstTime[channel][i]
			if b.resolution == 0 {
				continue
			}
			f := &b.factors
			if *isFirst {
				f[0] = int(r.Bits(7)) - 6
				*isFirst = false
			} else {
				change := int(r.VLC(d.codes.factors[1]))
				if change == longFactor8 {
					change += int(r.Bits(6))
				}
				f[0] = nextFactor8(f[2], change)
			}
			for j := range 2 {
				f[j+1] = f[j]
				if b.reuse<<j&2 == 0 {
					change := int(r.VLC(d.codes.factors[0]))
					if change == longNextFactor8 {
						change = longFactor8 + int(r.Bits(6))
					}
					f[j+1] = nextFactor8(f[j], change)
				}
			}
		}
	}
}

// nextFactor8 returns the index of a scale factor.
//
// Parameters:
//   - last: the index of the scale factor before.
//   - change: the difference from the stream.
func nextFactor8(last, change int) int { return (last+change-25)&0x7f - 6 }

// readLevels reads the levels of one band.
//
// Parameters:
//   - resolution: the resolution of the band.
//   - levels: the function writes the levels here.
func (d *decoder8) readLevels(resolution int, levels *[bandSamples]int32) {
	r := &d.bits
	// large returns the index of the table, which depends on the sum of the last levels.
	large := func(sum int32) int {
		if sum > largeLevels8[resolution] {
			return 1
		}
		return 0
	}
	switch resolution {
	case noiseResolution:
		d.addNoise(levels)
	case 0:
	case 1:
		for start := 0; start < bandSamples; start += halfBand {
			mask := d.readMask(halfBand, int(r.VLC(d.codes.ones)))
			for i := range halfBand {
				v := int32(0)
				if mask>>(halfBand-1-i)&1 != 0 {
					v = int32(r.Bits(1))<<1 - 1
				}
				levels[start+i] = v
			}
		}
	case 2:
		sum := 2 * largeLevels8[resolution]
		for i := 0; i < bandSamples; i += 3 {
			v := r.VLC(d.codes.triples[large(sum)])
			a, b, c := v%5-2, v/5%5-2, v/25-2
			levels[i], levels[i+1], levels[i+2] = a, b, c
			sum = sum>>1 + max(a, -a) + max(b, -b) + max(c, -c)
		}
	case 3, 4:
		for i := 0; i < bandSamples; i += 2 {
			v := r.VLC(d.codes.pairs[resolution-3])
			levels[i], levels[i+1] = v<<28>>28, v>>4
		}
	case 5, 6, 7, 8:
		sum := 2 * largeLevels8[resolution]
		for i := range levels {
			v := r.VLC(d.codes.levels[large(sum)][resolution-5])
			levels[i] = v
			sum = sum>>1 + max(v, -v)
		}
	default:
		low := resolution - highResolution8
		for i := range levels {
			levels[i] = r.VLC(d.codes.high)<<low | int32(r.Bits(low)) - (1<<(resolution-2) - 1)
		}
	}
}
