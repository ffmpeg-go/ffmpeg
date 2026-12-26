// Coefficients of second-order recursive filters
// Copyright (c) 2006-2008 Rob Sykes
// Copyright (c) 2013 Paul B Mahol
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

// Ported to Go from libavfilter/af_biquads.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// biquadCoefficients are the coefficients of the recursive part (a) and of the other part (b).
type biquadCoefficients struct{ a, b [3]float64 }

// widthType is the unit of the width of a filter.
type widthType int

const (
	widthHertz widthType = iota + 1
	widthOctave
	widthQ
	widthSlope
	widthKilohertz
)

// biquadDesign has the values that the coefficients are calculated from.
type biquadDesign struct {
	rate                   float64
	frequency, width, gain float64
	widthType              widthType
	onePole                bool // Use one pole. The default is two poles.
	constantSkirt          bool // Keep the gain of the sides of a band-pass filter constant.

	decibels  float64 // The gain that the direct structures use.
	angle     float64 // The frequency in radians for each sample.
	amplitude float64 // The square root of the gain factor.
	alpha     float64 // This value controls the width.
	sin, cos  float64 // The sine and the cosine of the angle.
}

// prepare calculates the values that all types of filters use. The result is false if the frequency or the width is not
// possible.
//
// Parameters:
//   - gain: the gain in decibels.
func (d *biquadDesign) prepare(gain float64) bool {
	d.angle = 2 * math.Pi * d.frequency / d.rate
	if d.angle > math.Pi || d.angle <= 0 || d.width <= 0 {
		return false
	}
	d.decibels, d.amplitude = gain, libm.Exp10(gain/40)
	d.sin, d.cos = libm.Sin(d.angle), libm.Cos(d.angle)
	switch d.widthType {
	case widthHertz:
		d.alpha = d.sin / (2 * d.frequency / d.width)
	case widthKilohertz:
		d.alpha = d.sin / (2 * d.frequency / float64(d.width*1000))
	case widthOctave:
		d.alpha = float64(d.sin * libm.Sinh(math.Ln2/2*d.width*d.angle/d.sin))
	case widthQ:
		d.alpha = d.sin / (2 * d.width)
	case widthSlope:
		d.alpha = float64(d.sin / 2 * math.Sqrt(float64((d.amplitude+1/d.amplitude)*(1/d.width-1))+2))
	}
	return true
}

// quality returns the width as a quality factor.
func (d *biquadDesign) quality() float64 {
	switch d.widthType {
	case widthHertz:
		return d.frequency / d.width
	case widthKilohertz:
		return d.frequency / float64(d.width*1000)
	case widthOctave:
		return 1 / (2 * libm.Sinh(math.Ln2/2*d.width*d.angle/d.sin))
	case widthSlope:
		a := libm.Exp10(d.gain / 40)
		return 1 / math.Sqrt(float64((a+1/a)*(1/d.width-1))+2)
	}
	return d.width
}

// biquadKind is a type of filter.
type biquadKind struct {
	// direct returns the coefficients for the direct structures. The first one is not always 1.
	direct func(d *biquadDesign) biquadCoefficients
	// zeroDelay returns the values for the structure "zdf". The first parameter is the tangent of half of the angle,
	// and the second one is the inverse of the quality factor. The results are the corrected parameters and the weights
	// of the input, of the band-pass output and of the low-pass output.
	zeroDelay func(d *biquadDesign, g, k float64) (float64, float64, [3]float64)
}

// resonance returns coefficients with the denominator that most of the filters with two poles have.
//
// Parameters:
//   - b0, b1, b2: the other coefficients.
func (d *biquadDesign) resonance(b0, b1, b2 float64) biquadCoefficients {
	return biquadCoefficients{[3]float64{1 + d.alpha, -2 * d.cos, 1 - d.alpha}, [3]float64{b0, b1, b2}}
}

// onePoleCoefficients returns the recursive coefficients of a low-pass or high-pass filter with one pole.
func (d *biquadDesign) onePoleCoefficients() [3]float64 {
	return [3]float64{1, -libm.Exp(-d.angle), 0}
}

// constantWeights returns a function for the field zeroDelay that does not change its parameters.
//
// Parameters:
//   - input, band, low: the weights. The weight of the band-pass output is multiplied with k.
func constantWeights(input, band, low float64) func(*biquadDesign, float64, float64) (float64, float64, [3]float64) {
	return func(_ *biquadDesign, g, k float64) (float64, float64, [3]float64) {
		return g, k, [3]float64{input, float64(band * k), low}
	}
}

// shelf returns the coefficients of a filter that changes the level of all frequencies on one side.
//
// Parameters:
//   - d: the values of the filter.
//   - beta: this value controls the slope.
//   - side: 1 to change the low frequencies, or -1 to change the high frequencies.
func shelf(d *biquadDesign, beta, side float64) biquadCoefficients {
	a := d.amplitude
	if d.onePole {
		a = libm.Exp10(d.decibels / 20)
		const quarter = math.Pi / 4
		half := float64(d.angle / 2)
		ro := float64(-side*libm.Sin(half-quarter)) / libm.Sin(half+quarter)
		alpha := 0.
		if a != 1 {
			n := (a + 1) / (a - 1)
			alpha = n - math.Copysign(math.Sqrt(float64(n*n)-1), n)
		}
		beta0 := float64(((1 + a) + float64((1-a)*alpha)) * 0.5)
		beta1 := float64(((1 - a) + float64((1+a)*alpha)) * 0.5)
		return biquadCoefficients{
			[3]float64{1 + float64(ro*alpha), -side * (ro + alpha), 0},
			[3]float64{beta0 + float64(ro*beta1), -side * (beta1 + float64(ro*beta0)), 0}}
	}
	turn, width := float64(side*float64((a-1)*d.cos)), float64(beta*d.alpha)
	middle := float64((a + 1) * d.cos)
	return biquadCoefficients{
		[3]float64{a + 1 + turn + width, -2 * side * (a - 1 + float64(side*middle)), a + 1 + turn - width},
		[3]float64{float64(a * (a + 1 - turn + width)), float64(2 * side * a * (a - 1 - float64(side*middle))),
			float64(a * (a + 1 - turn - width))}}
}

// musicalBeta returns the slope of the filters bass and treble.
func (d *biquadDesign) musicalBeta() float64 {
	a := d.amplitude
	return math.Sqrt(float64(a*a) + 1 - float64((a-1)*(a-1)))
}

// lowShelfDelay is the field zeroDelay of the filters that change low frequencies.
func lowShelfDelay(d *biquadDesign, g, k float64) (float64, float64, [3]float64) {
	a := libm.Exp10(d.gain / 40)
	return g / math.Sqrt(a), k, [3]float64{1, float64(k * (a - 1)), float64(a*a) - 1}
}

// highShelfDelay is the field zeroDelay of the filters that change high frequencies.
func highShelfDelay(d *biquadDesign, g, k float64) (float64, float64, [3]float64) {
	a := libm.Exp10(d.gain / 40)
	return float64(g * math.Sqrt(a)), k, [3]float64{float64(a * a), float64(k * (1 - a) * a), 1 - float64(a*a)}
}

var (
	bassKind = biquadKind{
		direct:    func(d *biquadDesign) biquadCoefficients { return shelf(d, d.musicalBeta(), 1) },
		zeroDelay: lowShelfDelay,
	}
	lowShelfKind = biquadKind{
		direct:    func(d *biquadDesign) biquadCoefficients { return shelf(d, 2*math.Sqrt(d.amplitude), 1) },
		zeroDelay: lowShelfDelay,
	}
	trebleKind = biquadKind{
		direct:    func(d *biquadDesign) biquadCoefficients { return shelf(d, d.musicalBeta(), -1) },
		zeroDelay: highShelfDelay,
	}
	highShelfKind = biquadKind{
		direct:    func(d *biquadDesign) biquadCoefficients { return shelf(d, 2*math.Sqrt(d.amplitude), -1) },
		zeroDelay: highShelfDelay,
	}
	tiltShelfKind = biquadKind{
		direct: lowShelfKind.direct,
		zeroDelay: func(d *biquadDesign, g, k float64) (float64, float64, [3]float64) {
			a := libm.Exp10(d.gain / 20)
			return g / math.Sqrt(a), k, [3]float64{1 / a, float64(k*(a-1)) / a, (float64(a*a) - 1) / a}
		},
	}
	equalizerKind = biquadKind{
		direct: func(d *biquadDesign) biquadCoefficients {
			up, down, middle := float64(d.alpha*d.amplitude), d.alpha/d.amplitude, -2*d.cos
			return biquadCoefficients{[3]float64{1 + down, middle, 1 - down}, [3]float64{1 + up, middle, 1 - up}}
		},
		zeroDelay: func(d *biquadDesign, g, _ float64) (float64, float64, [3]float64) {
			a := libm.Exp10(d.gain / 40)
			k := 1 / float64(d.quality()*a)
			return g, k, [3]float64{1, float64(k * (float64(a*a) - 1)), 0}
		},
	}
	bandPassKind = biquadKind{
		direct: func(d *biquadDesign) biquadCoefficients {
			if d.constantSkirt {
				return d.resonance(d.sin/2, 0, -d.sin/2)
			}
			return d.resonance(d.alpha, 0, -d.alpha)
		},
		zeroDelay: func(d *biquadDesign, g, k float64) (float64, float64, [3]float64) {
			if d.constantSkirt {
				return g, k, [3]float64{0, 1, 0}
			}
			return g, k, [3]float64{0, k, 0}
		},
	}
	bandRejectKind = biquadKind{
		direct:    func(d *biquadDesign) biquadCoefficients { return d.resonance(1, -2*d.cos, 1) },
		zeroDelay: constantWeights(1, -1, 0),
	}
	lowPassKind = biquadKind{
		direct: func(d *biquadDesign) biquadCoefficients {
			if d.onePole {
				a := d.onePoleCoefficients()
				return biquadCoefficients{a, [3]float64{1 + a[1], 0, 0}}
			}
			return d.resonance((1-d.cos)/2, 1-d.cos, (1-d.cos)/2)
		},
		zeroDelay: constantWeights(0, 0, 1),
	}
	highPassKind = biquadKind{
		direct: func(d *biquadDesign) biquadCoefficients {
			if d.onePole {
				a := d.onePoleCoefficients()
				return biquadCoefficients{a, [3]float64{(1 - a[1]) / 2, (a[1] - 1) / 2, 0}}
			}
			return d.resonance((1+d.cos)/2, -(1 + d.cos), (1+d.cos)/2)
		},
		zeroDelay: constantWeights(1, -1, -1),
	}
	allPassKind = biquadKind{
		direct: func(d *biquadDesign) biquadCoefficients {
			if d.onePole {
				k := libm.Tan(d.angle / 2)
				a := -(1 - k) / (1 + k)
				return biquadCoefficients{[3]float64{1, a, 0}, [3]float64{a, 1, 0}}
			}
			return d.resonance(1-d.alpha, -2*d.cos, 1+d.alpha)
		},
		zeroDelay: constantWeights(1, -2, 0),
	}
)

// scale divides all coefficients by the first one. Then it can change the output so that the gain at the frequency 0
// is 1.
//
// Parameters:
//   - normalize: change the output.
func (c *biquadCoefficients) scale(normalize bool) {
	first := c.a[0]
	for i := range c.a {
		c.a[i] /= first
		c.b[i] /= first
	}
	if sum := c.b[0] + c.b[1] + c.b[2]; normalize && math.Abs(sum) > 1e-6 {
		factor := (c.a[0] + c.a[1] + c.a[2]) / sum
		for i := range c.b {
			c.b[i] *= factor
		}
	}
}

// lattice converts the coefficients of a direct structure for the structure "latt".
func (c biquadCoefficients) lattice() biquadCoefficients {
	k1, v2 := c.a[2], c.b[2]
	k0 := c.a[1] / (1 + k1)
	v1 := c.b[1] - float64(v2*c.a[1])
	return biquadCoefficients{[3]float64{c.a[0], k0, k1},
		[3]float64{c.b[0] - float64(v1*k0) - float64(v2*k1), v1, v2}}
}

// stateVariable converts the coefficients of a direct structure for the structure "svf".
func (c biquadCoefficients) stateVariable() biquadCoefficients {
	return biquadCoefficients{[3]float64{c.a[0], -c.a[1], -c.a[2]},
		[3]float64{c.b[1] - float64(c.a[1]*c.b[0]), c.b[2] - float64(c.a[2]*c.b[0]), c.b[0]}}
}

// zeroDelay returns the coefficients for the structure "zdf".
//
// Parameters:
//   - kind: the type of the filter.
func (d *biquadDesign) zeroDelay(kind *biquadKind) biquadCoefficients {
	g, k, m := kind.zeroDelay(d, libm.Tan(math.Pi*d.frequency/d.rate), 1/d.quality())
	a0 := 1 / (1 + float64(g*(g+k)))
	a1 := float64(g * a0)
	return biquadCoefficients{[3]float64{a0, a1, float64(g * a1)}, m}
}
