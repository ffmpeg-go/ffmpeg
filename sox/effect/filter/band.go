// libSoX Bandpass effect file.     July 5, 1991
// Copyright 1991 Lance Norskog And Sundry Contributors
//
// This source code is freely redistributable and may be used for
// any purpose.  This copyright notice must be maintained.
// Lance Norskog And Sundry Contributors are not responsible for
// the consequences of using this software.

// Ported to Go from src/band.h in sox_ng 14.9.0.1.

package filter

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// resonator is a band-pass filter that has only poles. The formula is from MUSIC56K. It is also in Dodge and Jerse:
// Computer Music (1985), pages 186 to 189.
func resonator(s *shape) (coefficients, bool, error) {
	if s.width == 0 {
		s.width = s.frequency / 2
	}
	bandwidth := s.width // In hertz.
	switch s.widthType {
	case widthQ:
		bandwidth = s.frequency / s.width
	case widthOctaves:
		bandwidth = s.frequency * (math.Pow(2, s.width) - 1) * math.Pow(2, -0.5*s.width)
	}
	a2 := libm.Exp(-2 * math.Pi * bandwidth / s.rate)
	a1 := -4 * a2 / (1 + a2) * libm.Cos(2*math.Pi*s.frequency/s.rate)
	b0 := math.Sqrt(1-a1*a1/(4*a2)) * (1 - a2)
	return coefficients{[3]float64{b0}, [3]float64{1, a1, a2}}, true, nil
}

// noiseResonator is a [resonator] with a level for sounds without a pitch.
func noiseResonator(s *shape) (coefficients, bool, error) {
	f, active, err := resonator(s)
	a1, a2 := f.a[1], f.a[2]
	s.boost = math.Sqrt((float64((1+a2)*(1+a2))-float64(a1*a1))*(1-a2)/(1+a2)) / f.b[0]
	f.b[0] *= s.boost
	return f, active, err
}
