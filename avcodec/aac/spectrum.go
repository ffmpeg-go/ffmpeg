// Coefficients of AAC
// Copyright (c) 2005-2006 Oded Shimon ( ods15 ods15 dyndns org )
// Copyright (c) 2006-2007 Maxim Gavrilov ( maxim.gavrilov gmail com )
// Copyright (c) 2008-2013 Alex Converse <alex.converse@gmail.com>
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

// Ported to Go from libavcodec/aac/aacdec_proc_template.c, libavcodec/aac/aacdec_float.c and
// libavcodec/aac/aacdec_fixed_dequant.h in FFmpeg 9.1.

package aac

import (
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// bandType tells how a band is in the stream. The numbers from 1 to 11 are the numbers of the codebooks.
type bandType uint8

const (
	bandZero       bandType = 0
	bandEscape     bandType = 11 // The last codebook. It can contain large values.
	bandReserved   bandType = 12
	bandNoise      bandType = 13 // The band contains noise. The stream has only its energy.
	bandIntensity2 bandType = 14 // The band is a copy of the other channel with the opposite sign.
	bandIntensity  bandType = 15 // The band is a copy of the other channel.
)

// escapeValue is the value that shows a large value in the last codebook.
const escapeValue = 16

// codebook contains the Huffman codes for groups of coefficients.
type codebook struct {
	codes *bitio.VLC
	size  int    // The number of coefficients in a group: 4 or 2.
	signs uint32 // The mask for the next 4 bits, which can contain signs.

	// groups contains the coefficients of a group, with 8 bits for each one. A symbol of the codes has the number of signs in
	// the bits 0 to 2, and an index in the other bits. The next 4 bits of the stream are a part of the index if the group can
	// have signs.
	groups []uint32
}

// scaleBook contains the codes for the differences between scale factors.
var scaleBook = bitio.MustVLC(9, bitio.Codes(scaleLengths[:], scaleCodes[:]))

// ScaleBook returns the table for the difference between two scale factors, plus 60. The Windows Media Audio decoders use the same
// codes.
func ScaleBook() *bitio.VLC { return scaleBook }

// codebooks contains the codebooks. The index is the band type minus 1.
var codebooks = func() (books [bandEscape]codebook) {
	// These are the forms of the pairs of codebooks: the number of coefficients, the number of values that one coefficient can
	// have, and the smallest one. If the smallest value is zero, the signs are after the code.
	forms := [...]struct{ size, values, lowest int }{{4, 3, -1}, {4, 3, 0}, {2, 9, -4}, {2, 8, 0}, {2, 13, 0}, {2, 17, 0}}
	for i := range books {
		form, book := forms[i/2], &books[i]
		book.size = form.size
		patterns := 1
		if form.lowest == 0 {
			book.signs, patterns = 15, 16
		}
		codes := bitio.Codes(spectralLengths[i], spectralCodes[i])
		for symbol := range codes {
			var values [4]int
			count := 0
			for j, rest := form.size-1, symbol; j >= 0; j-- {
				values[j] = rest%form.values + form.lowest
				rest /= form.values
				if values[j] != 0 && form.lowest == 0 {
					count++
				}
			}
			codes[symbol].Symbol = int32(len(book.groups)<<3 | count)
			for pattern := range patterns {
				group, sign := uint32(0), 8
				for j, v := range values {
					if v != 0 && form.lowest == 0 {
						if pattern&sign != 0 {
							v = -v
						}
						sign >>= 1
					}
					group |= uint32(uint8(v)) << (8 * j)
				}
				book.groups = append(book.groups, group)
			}
		}
		book.codes = bitio.MustVLC(9, codes)
	}
	return books
}()

// next reads one group of coefficients.
//
// Parameters:
//   - r: the stream.
func (b *codebook) next(r *bitio.Reader) uint32 {
	symbol := uint32(r.VLC(b.codes))
	group := b.groups[symbol>>3+r.Peek(4)&b.signs]
	r.Skip(int(symbol & 7))
	return group
}

// read reads the coefficients of a band.
//
// Parameters:
//   - r: the stream.
//   - dst: gets the coefficients.
func (b *codebook) read(r *bitio.Reader, dst []int32) {
	if b.size == 4 {
		for ; len(dst) >= 4; dst = dst[4:] {
			g := b.next(r)
			dst[0], dst[1], dst[2], dst[3] = int32(int8(g)), int32(int8(g>>8)), int32(int8(g>>16)), int32(g)>>24
		}
		return
	}
	for ; len(dst) >= 2; dst = dst[2:] {
		g := b.next(r)
		dst[0], dst[1] = int32(int8(g)), int32(int8(g>>8))
	}
}

// readLarge reads the coefficients of a band with the last codebook. The result is an error if a value is too large.
//
// Parameters: refer to read.
func (b *codebook) readLarge(r *bitio.Reader, dst []int32) error {
	for ; len(dst) >= 2; dst = dst[2:] {
		g := b.next(r)
		dst[0], dst[1] = int32(int8(g)), int32(int8(g>>8))
		for i, v := range dst[:2] {
			if v != escapeValue && v != -escapeValue {
				continue
			}
			ones := bits.LeadingZeros32(^r.Peek(32))
			if ones > 8 {
				return fmt.Errorf("a coefficient is too large: %w", avutil.ErrInvalidData)
			}
			r.Skip(ones + 1)
			large := int32(1<<(ones+4) + r.Bits(ones+4))
			if v < 0 {
				large = -large
			}
			dst[i] = large
		}
	}
	return nil
}

// noise makes random numbers.
type noise int32

// next returns the next random number.
func (n *noise) next() int32 {
	*n = noise(uint32(*n)*1664525 + 1013904223)
	return int32(*n)
}

// fill replaces a band with noise.
//
// Parameters:
//   - band: the output.
//   - gain: the gain. It is negative.
func fill[T number](n *noise, band []T, gain T) {
	switch band := any(band).(type) {
	case []float32:
		energy := float32(0)
		for i := range band {
			v := float32(n.next())
			band[i] = v
			energy += float32(v * v)
		}
		scaleBand(band, band, float32(gain)/squareRoot(energy), 0)
	case []int32:
		energy := int64(1 << 30)
		for i := range band {
			v := n.next() >> 3
			band[i] = v
			energy += int64(v) * int64(v)
		}
		scaleNoise(band, int32(gain), rootFixed(int32(energy>>31)))
	}
}

// pulse is an addition to one coefficient.
type pulse struct {
	position  int
	amplitude int32
}

// readSpectrum reads the coefficients of a channel and multiplies them by their gains.
//
// Parameters:
//   - c: the channel.
//   - pulses: the pulses, or nil.
func (d *decoder[T]) readSpectrum(c *channel[T], pulses []pulse) error {
	bands, starts := c.bands, c.starts
	for window := range c.windows {
		clear(c.spectrum[window*shortStride+int(starts[bands]) : (window+1)*(1024/c.windows)])
	}
	first := 0 // The first coefficient of the group.
	for g := range c.groups {
		for band := range bands {
			index := g*bands + band
			kind, start, end := c.types[index], first+int(starts[band]), first+int(starts[band+1])
			for range c.groupLengths[g] {
				var err error
				switch coefficients := d.quantized[start:end]; {
				case kind == bandZero || kind >= bandIntensity2:
					clear(coefficients)
				case kind == bandNoise:
					fill(&d.noise, c.spectrum[start:end], c.gains[index])
				case kind == bandEscape:
					err = codebooks[bandEscape-1].readLarge(&d.bits, coefficients)
				default:
					codebooks[kind-1].read(&d.bits, coefficients)
				}
				if err != nil {
					return err
				}
				start, end = start+shortStride, end+shortStride
			}
		}
		first += int(c.groupLengths[g]) * shortStride
	}
	if isFixed[T]() {
		d.addPulses(c, pulses)
	}
	first = 0
	for g := range c.groups {
		for band := range bands {
			index := g*bands + band
			if c.types[index] == bandNoise {
				continue
			}
			start, end := first+int(starts[band]), first+int(starts[band+1])
			for range c.groupLengths[g] {
				restore(c.spectrum[start:end], d.quantized[start:end], c.gains[index], c.types[index] < bandNoise)
				start, end = start+shortStride, end+shortStride
			}
		}
		first += int(c.groupLengths[g]) * shortStride
	}
	if !isFixed[T]() {
		d.addPulses(c, pulses)
	}
	return nil
}

// restore converts the numbers in the stream to coefficients.
//
// Parameters:
//   - dst: gets the coefficients.
//   - src: the numbers.
//   - gain: the gain of the band.
//   - hasGain: false if the band has no coefficients in the stream. The gain has a different meaning then.
func restore[T number](dst []T, src []int32, gain T, hasGain bool) {
	switch dst := any(dst).(type) {
	case []float32:
		if !hasGain {
			clear(dst)
			return
		}
		table, src, gain := floatPowers(), src[:len(dst)], float32(gain)
		for i, v := range src {
			magnitude := table[max(v, -v)&(powerCount-1)]
			dst[i] = math.Float32frombits(math.Float32bits(magnitude)|uint32(v)&(1<<31)) * gain
		}
	case []int32:
		if !hasGain {
			copy(dst, src)
			return
		}
		table := fixedPowers()
		for i, v := range src[:len(dst)] {
			sign := v >> 31
			dst[i] = (table[(v^sign-sign)&(powerCount-1)] ^ sign) - sign
		}
		scaleFixed(dst, dst, int32(gain), 34)
	}
}

// addPulses adds pulses to the coefficients. The fixed-point decoder does this before [restore], and the other decoders do it
// after restore.
//
// Parameters:
//   - c: the channel.
//   - pulses: the pulses in the order of their positions.
func (d *decoder[T]) addPulses(c *channel[T], pulses []pulse) {
	band := 0
	for _, p := range pulses {
		for int(c.starts[band+1]) <= p.position {
			band++
		}
		if c.types[band] == bandNoise || c.gains[band] == 0 {
			continue
		}
		switch spectrum := any(&c.spectrum).(type) {
		case *[1024]int32:
			values := &d.quantized
			if band >= c.bands {
				values = spectrum // The function restore does not use this band.
			}
			if v := &values[p.position]; *v > 0 {
				*v += p.amplitude
			} else {
				*v -= p.amplitude
			}
		case *[1024]float32:
			v, gain, amplitude := &spectrum[p.position], float32(c.gains[band]), float32(p.amplitude)
			if *v /= gain; *v > 0 {
				*v = *v/squareRoot(squareRoot(*v)) + amplitude
			} else if *v < 0 {
				*v = *v/squareRoot(squareRoot(-*v)) - amplitude
			} else {
				*v = -amplitude
			}
			*v = float32(libm.Cbrt32(max(*v, -*v))**v) * gain
		}
	}
}

// squareRoot returns the square root of a number.
func squareRoot(v float32) float32 { return float32(math.Sqrt(float64(v))) }
