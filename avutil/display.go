// functions between the values of a picture and the light of a display
// Copyright (c) 2015 Kevin Wheatley <kevin.j.wheatley@gmail.com>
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

// Ported to Go from libavutil/csp.c in FFmpeg 9.1.

package avutil

import "math"

// Display converts between the values of a picture and the light of a display.
//
// The values are from 0 to 1. The light is in candelas for each square metre.
type Display struct {
	// Light converts red, green and blue values to light.
	Light func(v *[3]float64)
	// Values converts light to red, green and blue values.
	Values func(v *[3]float64)
}

// curve is a transfer function and its inverse for one component.
type curve struct {
	toLight, toValue func(v float64) float64
}

// power returns a curve that is a power function.
//
// Parameters:
//   - gamma: the exponent.
func power(gamma float64) curve {
	return curve{
		func(v float64) float64 { return math.Pow(max(v, 0), gamma) },
		func(v float64) float64 { return math.Pow(max(v, 0), 1/gamma) },
	}
}

// same is the curve of linear light.
func same(v float64) float64 { return v }

// srgb is the curve of IEC 61966-2-1.
var srgb = curve{
	func(v float64) float64 {
		const a = 1.055
		switch {
		case v < 0:
			return 0
		case v < 12.92*0.0031308:
			return v / 12.92
		}
		return math.Pow((v+(a-1))/a, 2.4)
	},
	func(v float64) float64 {
		const a = 1.055
		switch {
		case v < 0:
			return 0
		case v < 0.0031308:
			return 12.92 * v
		}
		return float64(a*math.Pow(v, 1/2.4)) - (a - 1)
	},
}

// These are the constants of SMPTE ST 2084.
const (
	pqC1 = 3424.0 / 4096
	pqC2 = 32 * 2413.0 / 4096
	pqC3 = 32 * 2392.0 / 4096
	pqM  = 128 * 2523.0 / 4096
	pqN  = 0.25 * 2610.0 / 4096
)

// pq is the curve of SMPTE ST 2084. Its light is not relative to the display.
var pq = curve{
	func(v float64) float64 {
		e := math.Pow(v, 1/pqM)
		if e < pqC1 {
			return 0
		}
		return 10000 * math.Pow((e-pqC1)/(pqC2-float64(pqC3*e)), 1/pqN)
	},
	func(v float64) float64 {
		if v < 0 {
			return 0
		}
		l := math.Pow(v/10000, pqN)
		return math.Pow((pqC1+float64(pqC2*l))/(1+float64(pqC3*l)), pqM)
	},
}

// hlg is the curve of ARIB STD-B67. The largest value is 1.
var hlg = curve{
	func(v float64) float64 {
		switch {
		case v < 0:
			return 0
		case v <= 0.5:
			return v * v / 3
		}
		return (math.Exp((v-hlgC)/hlgA) + hlgB) / 12
	},
	func(v float64) float64 {
		switch {
		case v < 0:
			return 0
		case v <= 1.0/12:
			return math.Sqrt(3 * v)
		}
		return float64(hlgA*math.Log(float64(12*v)-hlgB)) + hlgC
	},
}

// These are the constants of ARIB STD-B67.
const (
	hlgA = 0.17883277
	hlgB = 0.28466892
	hlgC = 0.55991073
)

// each makes a function for three components from a function for one component.
//
// Parameters:
//   - f: the function for one component.
func each(f func(v float64) float64) func(v *[3]float64) {
	return func(v *[3]float64) {
		for i := range v {
			v[i] = f(v[i])
		}
	}
}

// relative makes a display on which the value 1 has the light of white.
//
// Parameters:
//   - c: the curve.
//   - white, black: the light of white and of black.
func relative(c curve, white, black float64) Display {
	return Display{
		each(func(v float64) float64 { return float64((white-black)*c.toLight(v)) + black }),
		each(func(v float64) float64 { return c.toValue((v - black) / (white - black)) }),
	}
}

// reference makes the display of ITU-R BT.1886.
//
// Parameters: refer to [relative].
func reference(white, black float64) Display {
	whiteRoot, blackRoot := math.Pow(white, 1/2.4), math.Pow(black, 1/2.4)
	a := math.Pow(whiteRoot-blackRoot, 2.4)
	b := blackRoot / (whiteRoot - blackRoot)
	return Display{
		each(func(v float64) float64 {
			if v < -b {
				return 0
			}
			return a * math.Pow(v+b, 2.4)
		}),
		each(func(v float64) float64 {
			if v < 0 {
				return 0
			}
			return math.Pow(v/a, 1/2.4) - b
		}),
	}
}

// cinema makes the projector of SMPTE RP 431-2, for the curve of SMPTE ST 428-1.
//
// Parameters: refer to [relative].
func cinema(white, black float64) Display {
	const scale = 48.00
	const peak = 52.37
	parts := [3]float64{42.94 / scale, 1, 45.82 / scale}
	return Display{
		func(v *[3]float64) {
			for i, part := range parts {
				light := math.Pow(max(v[i], 0), 2.6) * peak / scale
				v[i] = float64(light*(float64(part*white)-float64(part*black))) + float64(part*black)
			}
		},
		func(v *[3]float64) {
			for i, part := range parts {
				light := (v[i] - float64(part*black)) / (float64(part*white) - float64(part*black))
				v[i] = math.Pow(max(light, 0)*scale/peak, 1/2.6)
			}
		},
	}
}

// broadcast makes the display of ITU-R BT.2100 for the curve of ARIB STD-B67.
//
// Parameters: refer to [relative].
func broadcast(white, black float64) Display {
	gamma := max(1.2+float64(0.42*math.Log10(white/1000)), 1)
	beta := math.Sqrt(3 * math.Pow(black/white, 1/gamma))
	luma := func(v *[3]float64) float64 { return float64(0.2627*v[0]) + float64(0.6780*v[1]) + float64(0.0593*v[2]) }
	return Display{
		func(v *[3]float64) {
			for i := range v {
				v[i] = hlg.toLight(float64((1-beta)*v[i]) + beta)
			}
			scale := white * math.Pow(max(luma(v), 0), gamma-1)
			for i := range v {
				v[i] *= scale
			}
		},
		func(v *[3]float64) {
			scale := 0.0
			if y := luma(v); y > 0 {
				scale = math.Pow(y/white, (1-gamma)/gamma) / white
			}
			for i := range v {
				v[i] = (hlg.toValue(v[i]*scale) - beta) / (1 - beta)
			}
		},
	}
}

// Display returns the display that a transfer function is for.
//
// Parameters:
//   - white, black: the light of the lightest and of the darkest value.
//
// The result ok is false if the transfer function is for a camera, or if it is not known.
func (v ColorTransfer) Display(white, black float64) (d Display, ok bool) {
	switch v {
	case TransferBT709, TransferSMPTE170M, TransferSMPTE240M, TransferIEC6196624, TransferBT1361ECG, TransferBT202010,
		TransferBT202012:
		return reference(white, black), true
	case TransferGamma22:
		return relative(power(2.2), white, black), true
	case TransferGamma28:
		return relative(power(2.8), white, black), true
	case TransferLinear:
		return relative(curve{same, same}, white, black), true
	case TransferIEC6196621:
		return relative(srgb, white, black), true
	case TransferSMPTE2084:
		return Display{each(pq.toLight), each(pq.toValue)}, true
	case TransferSMPTE428:
		return cinema(white, black), true
	case TransferAribStdB67:
		return broadcast(white, black), true
	}
	return Display{}, false
}
