// Pulses and line spectral frequencies of ACELP speech codecs
// Copyright (c) 2007, 2008 Vladimir Voroshilov
// Copyright (c) 2008 Reynaldo H. Verdejo Pinochet, Robert Swain, Colin McQuillan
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

// Ported to Go from libavcodec/acelp_vectors.c, libavcodec/acelp_pitch_delay.c and libavcodec/lsp.c in FFmpeg 9.1.

package celp

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// Pulses is a block that is zero at almost all positions.
type Pulses struct {
	Count     int
	Positions [10]int
	Signs     [10]float32
	Single    uint    // A bit is set for each pulse that does not repeat.
	Lag       int     // The distance to the next repetition of each pulse. It is more than 0.
	Factor    float32 // The change of the size for each repetition.
}

// Add adds the pulses to a block.
//
// Parameters:
//   - dst: the block.
//   - scale: the size of the pulses.
func (p *Pulses) Add(dst []float32, scale float32) {
	for i, x := range p.Positions[:p.Count] {
		for v := float32(p.Signs[i] * scale); ; v *= p.Factor {
			dst[x] += v
			if x += p.Lag; x >= len(dst) || p.Single>>i&1 != 0 {
				break
			}
		}
	}
}

// Clear sets a block to zero at the positions of the pulses.
//
// Parameters:
//   - dst: the block.
func (p *Pulses) Clear(dst []float32) {
	for i, x := range p.Positions[:p.Count] {
		for ; x < len(dst); x += p.Lag {
			if dst[x] = 0; p.Single>>i&1 != 0 {
				break
			}
		}
	}
}

// Disperse makes a block in which each pulse has the shape of a pattern. Refer to [AddTurned].
//
// Parameters:
//   - dst: the block.
//   - pattern: the pattern. It has the same length as the block.
func (p *Pulses) Disperse(dst, pattern []float32) {
	const most = 64
	var memory [2][most]float32
	size := len(dst)
	once, twice := memory[0][:size], memory[1][:size] // The patterns of a pulse that repeats one time and two times.
	if p.Lag < size {
		AddTurned(once, pattern, pattern, p.Lag, p.Factor)
		if p.Lag < size/2 {
			AddTurned(twice, pattern, once, p.Lag, p.Factor)
		}
	}
	clear(dst)
	for i, x := range p.Positions[:p.Count] {
		shape := twice
		if x >= size-p.Lag {
			shape = pattern
		} else if x >= size-2*p.Lag {
			shape = once
		}
		AddTurned(dst, dst, shape, x, p.Signs[i])
	}
}

// SetPairs reads two pulses for each track, as in 3GPP TS 26.090 for 12.2 kbit/s.
//
// Parameters:
//   - codes: the codes of the pulses. The bit after the position is the sign.
//   - positions: the position for each code.
//   - tracks: the number of tracks.
//   - bits: the number of bits of a position.
func (p *Pulses) SetPairs(codes []uint16, positions []uint8, tracks, bits int) {
	p.Single, p.Count = 0, 2*tracks
	for i := range tracks {
		first, second := int(codes[2*i+1]), int(codes[2*i])
		mask := 1<<bits - 1
		sign := float32(1)
		if first>>bits&1 != 0 {
			sign = -1
		}
		p.setPair(2*i+1, 2*i, int(positions[first&mask])+i, int(positions[second&mask])+i, sign)
	}
}

// setPair sets two pulses. The order of their positions tells if the signs are different.
//
// Parameters:
//   - i, j: the indexes of the pulses.
//   - first, second: the positions.
//   - sign: the sign of the first pulse.
func (p *Pulses) setPair(i, j, first, second int, sign float32) {
	p.Positions[i], p.Signs[i] = first, sign
	p.Positions[j], p.Signs[j] = second, sign
	if second < first {
		p.Signs[j] = -sign
	}
}

// SetPair sets two pulses, the second one 4 indexes after the first one. Refer to [Pulses.SetPairs].
//
// Parameters:
//   - i: the index of the first pulse.
//   - first, second: the positions.
//   - sign: the sign of the first pulse.
func (p *Pulses) SetPair(i, first, second int, sign float32) { p.setPair(i, i+4, first, second, sign) }

// PredictGain calculates the size of the pulses from the energy of the last blocks.
//
// Parameters:
//   - factor: the factor from the stream.
//   - energy: the mean energy of the samples in the block with the pulses.
//   - errors: the errors of the last four predictions, in dB. The function adds the present one.
//   - mean: the mean energy in dB.
//   - weights: the factors for the errors.
func PredictGain(factor, energy float32, errors *[4]float32, mean float32, weights *[4]float32) float32 {
	if energy == 0 {
		energy = 1
	}
	level := libm.Exp10(float64(0.05 * float64(Dot(weights[:], errors[:])+mean)))
	gain := float32(float64(float64(factor)*level) / float64(float32(math.Sqrt(float64(energy)))))
	copy(errors[:], errors[1:])
	errors[3] = float32(20 * float64(libm.Log1032(factor)))
	return gain
}

// These are the limits of the pitch for the codecs with 8000 samples in a second.
const (
	LeastLag = 20
	MostLag  = 143
)

// Lag reads a pitch with a resolution of 1/3 of a sample.
//
// Parameters:
//   - code: the code from the stream.
//   - last: the last pitch.
//   - isFull: the code does not depend on the last pitch.
//   - bits: the number of bits of a code that depends on the last pitch.
//
// The result third is from -1 to 1.
func Lag(code, last int, isFull bool, bits int) (lag, third int) {
	switch {
	case isFull && code < 197:
		code += 59
	case isFull:
		code = 3*code - 335
	case bits == 4:
		low := min(max(last-5, LeastLag), MostLag-9)
		switch {
		case code < 4:
			code = 3*(code+low) + 1
		case code < 12:
			code += 3*low + 7
		default:
			code = 3*(code+low-6) + 1
		}
	case bits == 5:
		code += 3*min(max(last-10, LeastLag), MostLag-19) - 1
	default:
		code += 3*min(max(last-5, LeastLag), MostLag-9) - 1
	}
	lag = code * 10923 >> 15 // This divides by 3.
	return lag, code - 3*lag - 1
}

// Separate increases the distance between line spectral frequencies. If the distance is too small, the filter is not stable.
//
// Parameters:
//   - lsf: the frequencies.
//   - gap: the smallest distance.
func Separate(lsf []float32, gap float64) {
	last := 0.0
	for i, v := range lsf {
		lsf[i] = float32(max(float64(v), last+gap))
		last = float64(lsf[i])
	}
}

// Cosines changes line spectral frequencies to line spectral pairs.
//
// Parameters:
//   - lsp: the pairs.
//   - lsf: the frequencies. The value 1 is the sample rate.
func Cosines(lsp []float64, lsf []float32) {
	for i, v := range lsf {
		lsp[i] = libm.Cos(float64(2 * math.Pi * float64(v)))
	}
}

const mostHalf = 10 // The half of the largest number of coefficients.

// polynomial calculates the coefficients of the product of the polynomials for each second pair.
//
// Parameters:
//   - f: the coefficients.
//   - lsp: the pairs. The function uses the pairs 0, 2, 4 and so on.
func polynomial(f, lsp []float64) {
	f[0], f[1] = 1, float64(-2*lsp[0])
	for i := 2; i < len(f); i++ {
		v := float64(-2 * lsp[2*i-2])
		f[i] = float64(v*f[i-1]) + float64(2*f[i-2])
		for j := i - 1; j > 1; j-- {
			f[j] += float64(f[j-1]*v) + f[j-2]
		}
		f[1] += v
	}
}

// Coefficients changes line spectral pairs to the coefficients of a filter.
//
// Parameters:
//   - lpc: the coefficients.
//   - lsp: the pairs. Their number is the same.
func Coefficients(lpc []float32, lsp []float64) {
	var p, q [mostHalf + 1]float64
	half := len(lpc) / 2
	polynomial(p[:half+1], lsp)
	polynomial(q[:half+1], lsp[1:])
	for i := range half {
		a, b := p[i+1]+p[i], q[i+1]-q[i]
		lpc[i] = float32(float64(0.5 * (a + b)))
		lpc[len(lpc)-1-i] = float32(float64(0.5 * (a - b)))
	}
}

// CoefficientsWide does the same as [Coefficients] for immittance spectral pairs, which AMR-WB uses.
//
// Parameters: refer to Coefficients.
func CoefficientsWide(lpc []float32, lsp []float64) {
	var p, q [mostHalf + 1]float64
	order := len(lpc)
	half, last := order/2, lsp[order-1]
	polynomial(p[:half+1], lsp)
	polynomial(q[1:half+1], lsp[1:]) // The coefficient before the first one is 0.
	for i := 1; i < half; i++ {
		a := float64(p[i] * (1 + last))
		b := float64((q[i+1] - q[i-1]) * (1 - last))
		lpc[i-1] = float32(float64((a + b) * 0.5))
		lpc[order-1-i] = float32(float64((a - b) * 0.5))
	}
	lpc[half-1] = float32(float64(float64((1+last)*p[half]) * 0.5))
	lpc[order-1] = float32(last)
}
