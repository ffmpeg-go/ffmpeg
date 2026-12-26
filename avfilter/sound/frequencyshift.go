// The filters afreqshift and aphaseshift, which move all frequencies or phases by the same value.
// Copyright (c) Paul B Mahol
// Copyright (c) Laurent de Soras, 2005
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

// Ported to Go from libavfilter/af_afreqshift.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	shift := func(name, description string, limit float64, moving bool) effectKind {
		return effectKind{
			name: name, description: description, options: []string{"shift", "level", "order"},
			timeline: avfilter.GenericTimeline, formats: realFormats,
			make: func(o *avutil.Options) (processor, error) {
				s := &shifter{shift: o.Float("shift", 0, -limit, limit), level: o.Float("level", 1, 0, 1), order: o.Int("order", 8, 1, 16), moving: moving}
				return &realProcessor{single: runShifter[float32](s), double: runShifter[float64](s)}, nil
			},
		}
	}
	registerEffects(
		shift("afreqshift", "Apply frequency shifting to input audio.", math.MaxInt32, true),
		shift("aphaseshift", "Apply phase shifting to input audio.", 1, false),
	)
}

// shifter makes two versions of the sound with a phase difference of 90 degrees. A rotation of this pair changes the phase.
type shifter struct {
	shift, level float64
	order        int  // The number of sections in each of the two chains.
	moving       bool // The rotation continues, thus the frequency changes.
}

// phaseSection is an allpass filter of the second order. It changes only the phase.
type phaseSection[F real] struct{ in1, in2, out1, out2 F }

// next returns the output for a sample.
//
// Parameters:
//   - factor: the coefficient.
//   - x: the sample.
func (p *phaseSection[F]) next(factor, x F) F {
	y := F(factor*(x+p.out2)) - p.in2
	p.in1, p.in2, p.out1, p.out2 = x, p.in1, y, p.out1
	return y
}

// runShifter returns the function that prepares the filter for an input.
//
// Parameters:
//   - s: the options.
func runShifter[F real](s *shifter) func(in *avfilter.Link) change {
	return func(in *avfilter.Link) change {
		factors := make([]F, 2*s.order)
		for i, v := range phaseFactors(len(factors), 2*20/float64(in.SampleRate)) {
			factors[i] = F(v)
		}
		states := make([]phaseSection[F], in.Layout.Channels*len(factors))
		m, level, position := mathOf[F](), F(s.level), int64(0)
		shift, period := F(s.shift), F(1/float64(in.SampleRate))
		// rotation returns the sine and the cosine of the angle for a sample.
		rotation := func(n int64) (sine, cosine F) {
			turns := float64(F(F(shift*F(n)) * period))
			angle := F(2 * math.Pi * (turns - math.Trunc(turns)))
			return m.sin(angle), m.cos(angle)
		}
		if !s.moving {
			angle := float64(F(s.shift * math.Pi))
			sine, cosine := F(libm.Sin(angle)), F(libm.Cos(angle))
			rotation = func(int64) (F, F) { return sine, cosine }
		}
		return func(frame *avutil.Frame, _ bool) {
			eachChannel(frame, func(c int, samples []F, _ int) {
				sections := states[c*len(factors):][:len(factors)]
				for n, x := range samples {
					first, second := x, x
					for i := range s.order {
						first = sections[i].next(factors[i], first)
						second = sections[s.order+i].next(factors[s.order+i], second)
					}
					second = sections[len(sections)-1].out2 // The second chain has a delay of one sample.
					sine, cosine := rotation(position + int64(n))
					samples[n] = F((F(first*cosine) - F(second*sine)) * level)
				}
			})
			position += int64(frame.Samples)
		}
	}
}

// phaseFactors designs the two chains of allpass filters as an elliptic filter.
//
// Parameters:
//   - count: the number of coefficients.
//   - transition: the width of the range without the correct phase difference, relative to the sample rate.
//
// The first half of the result is for the first chain.
func phaseFactors(count int, transition float64) []float64 {
	k := libm.Tan((1 - transition*2) * math.Pi / 4)
	k = float64(k * k)
	root := libm.Pow(1-float64(k*k), 0.25)
	e := 0.5 * (1 - root) / (1 + root)
	square := float64(e * e)
	fourth := float64(square * square)
	q := float64(e * (1 + float64(fourth*(2+float64(fourth*(15+float64(150*fourth)))))))

	order := 2*count + 1
	// sum adds the terms of a theta function until they are very small.
	sum := func(first int64, term func(i int64) float64) (total float64) {
		sign := 1.
		if first > 0 {
			sign = -1
		}
		for i := first; ; i++ {
			v := float64(term(i) * sign)
			total += v
			if sign = -sign; !(math.Abs(v) > 1e-100) {
				return total
			}
		}
	}
	factors := make([]float64, count)
	for n := range factors {
		c := int64(n + 1)
		numerator := sum(0, func(i int64) float64 {
			return float64(integerPower(q, i*(i+1)) * libm.Sin(float64(float64((i*2+1)*c)*math.Pi)/float64(order)))
		})
		denominator := sum(1, func(i int64) float64 {
			return float64(integerPower(q, i*i) * libm.Cos(float64(float64(i*2*c)*math.Pi)/float64(order)))
		})
		w := float64(numerator*libm.Pow(q, 0.25)) / (denominator + 0.5)
		w = float64(w * w)
		x := math.Sqrt(float64((1-float64(w*k))*(1-w/k))) / (1 + w)
		factors[n/2+n&1*count/2] = (1 - x) / (1 + x)
	}
	return factors
}

// integerPower returns x to the power n. The order of the steps has an effect on the last bit.
//
// Parameters:
//   - x: the number.
//   - n: the exponent. It is not negative.
func integerPower(x float64, n int64) float64 {
	result := 1.
	for ; n != 0; n >>= 1 {
		if n&1 != 0 {
			result = float64(result * x)
		}
		x = float64(x * x)
	}
	return result
}
