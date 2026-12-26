// Function: *unnormalized* fft transform
//
// The OggVorbis source code is (C) copyright 1994-2001 by the XIPHOPHORUS Company http://www.xiph.org/
// The file COPYING has the licence.

// Ported to Go from libspeexdsp/smallft.c in SpeexDSP 1.2.1.

package speex

import (
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// A transform changes a real signal into its frequencies, and back. The result is not normalized.
//
// The spectrum has the real part of the frequency 0, and then the real and the imaginary part of each subsequent frequency. If
// the length is even, the last value is the real part of the highest frequency.
//
// The calculation is the same as in FFTPACK. The dsp package has a faster transform, but its rounding errors are different. This
// would change some samples of the output.
type transform struct {
	stages []stage
	spare  []float32
}

// stage is one step of the transform. It joins groups of radix short spectra into longer spectra.
type stage struct {
	radix   int
	length  int         // The length of a short spectrum.
	count   int         // The number of groups.
	twiddle [][]float32 // For each short spectrum but the first, the factors for its frequencies: cosine and sine.

	turns [][2]float32 // The cosine and the sine of the angles k/radix. Only for the general radix.
}

// newTransform makes the tables for a length.
//
// Parameters:
//   - n: the length, 2 or more.
func newTransform(n int) *transform {
	t := &transform{spare: make([]float32, n)}
	step := float32(2*math.Pi) / float32(n)
	count := 1
	for _, radix := range factors(n) {
		s := stage{radix: radix, length: n / (count * radix), count: count}
		for j := 1; j < radix; j++ {
			angle := float32(j*count) * step
			table := make([]float32, (s.length-1)/2*2)
			for i := 0; i < len(table); i += 2 {
				a := float64(float32(float32(i/2+1) * angle))
				table[i], table[i+1] = float32(libm.Cos(a)), float32(libm.Sin(a))
			}
			s.twiddle = append(s.twiddle, table)
		}
		if radix > 4 || radix == 3 {
			s.turns = turns(radix)
		}
		t.stages = append(t.stages, s)
		count *= radix
	}
	return t
}

// factors returns the factors of a length. The factor 4 comes before the factors 3 and 5, and a factor 2 is the first one.
//
// Parameters:
//   - n: the length.
func factors(n int) []int {
	var list []int
	for _, f := range []int{4, 2, 3, 5} {
		for ; n%f == 0; n /= f {
			if f == 2 {
				list = slices.Insert(list, 0, f)
			} else {
				list = append(list, f)
			}
		}
	}
	for f := 7; n > 1; f += 2 {
		for ; n%f == 0; n /= f {
			list = append(list, f)
		}
	}
	return list
}

// turns returns the cosine and the sine of the angles of a stage. They come from a recurrence, as in the C version.
//
// Parameters:
//   - radix: the radix.
func turns(radix int) [][2]float32 {
	angle := float64(float32(2*math.Pi) / float32(radix))
	one := [2]float32{float32(libm.Cos(angle)), float32(libm.Sin(angle))}
	list := make([][2]float32, (radix+1)/2)
	list[0] = [2]float32{1, 0}
	for i := 1; i < len(list); i++ {
		list[i] = turn(one, list[i-1])
	}
	return list
}

// turn adds two angles.
//
// Parameters:
//   - a, b: the cosine and the sine of each angle.
func turn(a, b [2]float32) [2]float32 {
	return [2]float32{float32(a[0]*b[0]) - float32(a[1]*b[1]), float32(a[0]*b[1]) + float32(a[1]*b[0])}
}

// forward changes a signal into its spectrum.
//
// Parameters:
//   - data: the signal. It receives the spectrum.
func (t *transform) forward(data []float32) {
	in, out := data, t.spare
	for i := len(t.stages) - 1; i >= 0; i-- {
		s := &t.stages[i]
		switch s.radix {
		case 2:
			s.forward2(in, out)
		case 4:
			s.forward4(in, out)
		default:
			s.forwardAny(in, out)
			continue // The result is in the first list.
		}
		in, out = out, in
	}
	copy(data, in)
}

// backward changes a spectrum into its signal.
//
// Parameters:
//   - data: the spectrum. It receives the signal.
func (t *transform) backward(data []float32) {
	in, out := data, t.spare
	for i := range t.stages {
		s := &t.stages[i]
		switch s.radix {
		case 2:
			s.backward2(in, out)
		case 3:
			s.backward3(in, out)
		case 4:
			s.backward4(in, out)
		default:
			s.backwardAny(in, out)
			continue // The result is in the first list.
		}
		in, out = out, in
	}
	copy(data, in)
}

// short returns one of the short spectra. The spectra with the same number j are together.
//
// Parameters:
//   - data: the values of the stage.
//   - j: the number of the spectrum in its group.
//   - k: the number of the group.
func (s *stage) short(data []float32, j, k int) []float32 {
	return data[(j*s.count+k)*s.length:][:s.length:s.length]
}

// part returns a part of a long spectrum. The parts of one spectrum are together.
//
// Parameters:
//   - data: the values of the stage.
//   - j: the number of the part.
//   - k: the number of the group.
func (s *stage) part(data []float32, j, k int) []float32 {
	return data[(k*s.radix+j)*s.length:][:s.length:s.length]
}

// rotate multiplies two parts of a complex number by a factor.
//
// Parameters:
//   - w: the table of the factors.
//   - i: the position of the imaginary part in the spectrum.
//   - re, im: the number.
func rotate(w []float32, i int, re, im float32) (float32, float32) {
	c, s := w[i-2], w[i-1]
	return float32(c*re) - float32(s*im), float32(c*im) + float32(s*re)
}

// rotateBack multiplies a complex number in a spectrum by the conjugate of a factor.
//
// Parameters:
//   - w: the table of the factors.
//   - x: the spectrum.
//   - i: the position of the imaginary part.
func rotateBack(w, x []float32, i int) (float32, float32) {
	c, s := w[i-2], w[i-1]
	return float32(c*x[i-1]) + float32(s*x[i]), float32(c*x[i]) - float32(s*x[i-1])
}

// forward2 is the step for the radix 2.
//
// Parameters:
//   - in: the short spectra.
//   - out: receives the long spectra.
func (s *stage) forward2(in, out []float32) {
	last := s.length - 1
	for k := range s.count {
		a, b := s.short(in, 0, k), s.short(in, 1, k)
		x, y := s.part(out, 0, k), s.part(out, 1, k)
		x[0], y[last] = a[0]+b[0], a[0]-b[0]
		for i := 2; i <= last; i += 2 {
			m := s.length - i // The position of the mirror frequency.
			re, im := rotateBack(s.twiddle[0], b, i)
			x[i-1], x[i] = a[i-1]+re, a[i]+im
			y[m-1], y[m] = a[i-1]-re, im-a[i]
		}
		if s.length%2 == 0 {
			y[0], x[last] = -b[last], a[last]
		}
	}
}

// backward2 is the opposite of [stage.forward2].
//
// Parameters:
//   - in: the long spectra.
//   - out: receives the short spectra.
func (s *stage) backward2(in, out []float32) {
	last := s.length - 1
	for k := range s.count {
		a, b := s.part(in, 0, k), s.part(in, 1, k)
		x, y := s.short(out, 0, k), s.short(out, 1, k)
		x[0], y[0] = a[0]+b[last], a[0]-b[last]
		for i := 2; i <= last; i += 2 {
			m := s.length - i
			x[i-1], x[i] = a[i-1]+b[m-1], a[i]-b[m]
			y[i-1], y[i] = rotate(s.twiddle[0], i, a[i-1]-b[m-1], a[i]+b[m])
		}
		if s.length%2 == 0 {
			x[last], y[last] = a[last]+a[last], -(b[0] + b[0])
		}
	}
}

// backward3 is the step for the radix 3 from the long spectra to the short spectra.
//
// Parameters:
//   - in: the long spectra.
//   - out: receives the short spectra.
func (s *stage) backward3(in, out []float32) {
	const cos, sin = -.5, float32(.8660254037844386)
	last := s.length - 1
	for k := range s.count {
		a, b, c := s.part(in, 0, k), s.part(in, 1, k), s.part(in, 2, k)
		x, y, z := s.short(out, 0, k), s.short(out, 1, k), s.short(out, 2, k)

		sum := b[last] + b[last]
		middle := a[0] + float32(cos*sum)
		side := float32(sin * (c[0] + c[0]))
		x[0], y[0], z[0] = a[0]+sum, middle-side, middle+side
		for i := 2; i <= last; i += 2 {
			m := s.length - i
			sumRe, sumIm := c[i-1]+b[m-1], c[i]-b[m]
			middleRe, middleIm := a[i-1]+float32(cos*sumRe), a[i]+float32(cos*sumIm)
			sideRe, sideIm := float32(sin*(c[i-1]-b[m-1])), float32(sin*(c[i]+b[m]))
			x[i-1], x[i] = a[i-1]+sumRe, a[i]+sumIm
			y[i-1], y[i] = rotate(s.twiddle[0], i, middleRe-sideIm, middleIm+sideRe)
			z[i-1], z[i] = rotate(s.twiddle[1], i, middleRe+sideIm, middleIm-sideRe)
		}
	}
}

// forward4 is the step for the radix 4.
//
// Parameters:
//   - in: the short spectra.
//   - out: receives the long spectra.
func (s *stage) forward4(in, out []float32) {
	const half = float32(math.Sqrt2 / 2)
	last := s.length - 1
	for k := range s.count {
		a, b, c, d := s.short(in, 0, k), s.short(in, 1, k), s.short(in, 2, k), s.short(in, 3, k)
		x, y, z, w := s.part(out, 0, k), s.part(out, 1, k), s.part(out, 2, k), s.part(out, 3, k)

		odd, even := b[0]+d[0], a[0]+c[0]
		x[0], w[last] = odd+even, even-odd
		y[last], z[0] = a[0]-c[0], d[0]-b[0]
		for i := 2; i <= last; i += 2 {
			m := s.length - i
			bRe, bIm := rotateBack(s.twiddle[0], b, i)
			cRe, cIm := rotateBack(s.twiddle[1], c, i)
			dRe, dIm := rotateBack(s.twiddle[2], d, i)
			oddRe, oddIm := bRe+dRe, bIm+dIm
			evenRe, evenIm := a[i-1]+cRe, a[i]+cIm
			x[i-1], x[i] = oddRe+evenRe, oddIm+evenIm
			w[m-1], w[m] = evenRe-oddRe, oddIm-evenIm
			oddRe, oddIm = dRe-bRe, bIm-dIm
			evenRe, evenIm = a[i-1]-cRe, a[i]-cIm
			y[m-1], y[m] = evenRe-oddIm, oddRe-evenIm
			z[i-1], z[i] = oddIm+evenRe, oddRe+evenIm
		}
		if s.length%2 == 0 {
			sum, difference := float32(-half*(b[last]+d[last])), float32(half*(b[last]-d[last]))
			x[last], z[last] = difference+a[last], a[last]-difference
			y[0], w[0] = sum-c[last], sum+c[last]
		}
	}
}

// backward4 is the opposite of [stage.forward4].
//
// Parameters:
//   - in: the long spectra.
//   - out: receives the short spectra.
func (s *stage) backward4(in, out []float32) {
	last := s.length - 1
	for k := range s.count {
		a, b, c, d := s.part(in, 0, k), s.part(in, 1, k), s.part(in, 2, k), s.part(in, 3, k)
		x, y, z, w := s.short(out, 0, k), s.short(out, 1, k), s.short(out, 2, k), s.short(out, 3, k)

		difference, sum := a[0]-d[last], a[0]+d[last]
		real, imaginary := b[last]+b[last], c[0]+c[0]
		x[0], y[0], z[0], w[0] = sum+real, difference-imaginary, sum-real, difference+imaginary
		for i := 2; i <= last; i += 2 {
			m := s.length - i
			evenRe, evenIm := a[i-1]+d[m-1], a[i]-d[m]
			oddRe, oddIm := c[i-1]+b[m-1], c[i]-b[m]
			x[i-1], x[i] = evenRe+oddRe, evenIm+oddIm
			z[i-1], z[i] = rotate(s.twiddle[1], i, evenRe-oddRe, evenIm-oddIm)
			evenRe, evenIm = a[i-1]-d[m-1], a[i]+d[m]
			oddRe, oddIm = c[i-1]-b[m-1], c[i]+b[m]
			y[i-1], y[i] = rotate(s.twiddle[0], i, evenRe-oddIm, evenIm+oddRe)
			w[i-1], w[i] = rotate(s.twiddle[2], i, evenRe+oddIm, evenIm-oddRe)
		}
		if s.length%2 == 0 {
			sumIm, sumRe := b[0]+d[0], a[last]+c[last]
			differenceIm, differenceRe := d[0]-b[0], a[last]-c[last]
			x[last], z[last] = sumRe+sumRe, differenceIm+differenceIm
			y[last] = math.Sqrt2 * (differenceRe - sumIm)
			w[last] = -math.Sqrt2 * (differenceRe + sumIm)
		}
	}
}

// forwardAny is the step for all other radixes, which are odd.
//
// Parameters:
//   - data: the short spectra. It receives the long spectra.
//   - spare: a list for the calculation.
func (s *stage) forwardAny(data, spare []float32) {
	last := s.length - 1
	group := s.count * s.length
	copy(spare[:group], data)
	for j := 1; j < s.radix; j++ {
		for k := range s.count {
			from, to := s.short(data, j, k), s.short(spare, j, k)
			to[0] = from[0]
			for i := 2; i <= last; i += 2 {
				to[i-1], to[i] = rotateBack(s.twiddle[j-1], from, i)
			}
		}
	}
	for j := 1; j < (s.radix+1)/2; j++ {
		for k := range s.count {
			a, b := s.short(spare, j, k), s.short(spare, s.radix-j, k)
			x, y := s.short(data, j, k), s.short(data, s.radix-j, k)
			x[0], y[0] = a[0]+b[0], b[0]-a[0]
			for i := 2; i <= last; i += 2 {
				x[i-1], x[i] = a[i-1]+b[i-1], a[i]+b[i]
				y[i-1], y[i] = a[i]-b[i], b[i-1]-a[i-1]
			}
		}
	}
	s.combine(data, spare)
	for k := range s.count {
		copy(s.part(data, 0, k), s.short(spare, 0, k))
	}
	for j := 1; j < (s.radix+1)/2; j++ {
		for k := range s.count {
			a, b := s.short(spare, j, k), s.short(spare, s.radix-j, k)
			x, y := s.part(data, 2*j-1, k), s.part(data, 2*j, k)
			x[last], y[0] = a[0], b[0]
			for i := 2; i <= last; i += 2 {
				m := s.length - i
				y[i-1], y[i] = a[i-1]+b[i-1], a[i]+b[i]
				x[m-1], x[m] = a[i-1]-b[i-1], b[i]-a[i]
			}
		}
	}
}

// backwardAny is the opposite of [stage.forwardAny].
//
// Parameters:
//   - data: the long spectra. It receives the short spectra.
//   - spare: a list for the calculation.
func (s *stage) backwardAny(data, spare []float32) {
	last := s.length - 1
	for k := range s.count {
		copy(s.short(spare, 0, k), s.part(data, 0, k))
	}
	for j := 1; j < (s.radix+1)/2; j++ {
		for k := range s.count {
			a, b := s.part(data, 2*j-1, k), s.part(data, 2*j, k)
			x, y := s.short(spare, j, k), s.short(spare, s.radix-j, k)
			x[0], y[0] = a[last]+a[last], b[0]+b[0]
			for i := 2; i <= last; i += 2 {
				m := s.length - i
				x[i-1], x[i] = b[i-1]+a[m-1], b[i]-a[m]
				y[i-1], y[i] = b[i-1]-a[m-1], b[i]+a[m]
			}
		}
	}
	s.combine(spare, data)
	for j := 1; j < (s.radix+1)/2; j++ {
		for k := range s.count {
			a, b := s.short(data, j, k), s.short(data, s.radix-j, k)
			x, y := s.short(spare, j, k), s.short(spare, s.radix-j, k)
			x[0], y[0] = a[0]-b[0], a[0]+b[0]
			for i := 2; i <= last; i += 2 {
				x[i-1], x[i] = a[i-1]-b[i], a[i]+b[i-1]
				y[i-1], y[i] = a[i-1]+b[i], a[i]-b[i-1]
			}
		}
	}
	for j := 1; j < s.radix; j++ {
		for k := range s.count {
			from, to := s.short(spare, j, k), s.short(data, j, k)
			to[0] = from[0]
			for i := 2; i <= last; i += 2 {
				to[i-1], to[i] = rotate(s.twiddle[j-1], i, from[i-1], from[i])
			}
		}
	}
}

// combine calculates a short transform over the spectra of each group. The first half of the spectra contains sums, which get
// cosines as factors. The second half contains differences, which get sines.
//
// Parameters:
//   - in: the spectra.
//   - out: receives the result.
func (s *stage) combine(in, out []float32) {
	size := s.count * s.length
	at := func(data []float32, j int) []float32 { return data[j*size:][:size:size] }
	first := at(in, 0)
	for l := 1; l < (s.radix+1)/2; l++ {
		x, y := at(out, l), at(out, s.radix-l)
		step := s.turns[l]
		a, b := at(in, 1), at(in, s.radix-1)
		for i := range x {
			x[i] = first[i] + float32(step[0]*a[i])
			y[i] = step[1] * b[i]
		}
		angle := step
		for j := 2; j < (s.radix+1)/2; j++ {
			angle = turn(step, angle)
			a, b := at(in, j), at(in, s.radix-j)
			for i := range x {
				x[i] += float32(angle[0] * a[i])
				y[i] += float32(angle[1] * b[i])
			}
		}
	}
	sum := at(out, 0)
	copy(sum, first)
	for j := 1; j < (s.radix+1)/2; j++ {
		for i, v := range at(in, j) {
			sum[i] += v
		}
	}
}
