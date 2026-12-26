// libSoX Biquad filter common functions and effects
// Copyright (c) 2006-8 robs@users.sourceforge.net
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

// Ported to Go from src/biquad.c, src/biquad.h and src/biquads.c in sox_ng 14.9.0.1.
//
// Robert Bristow-Johnson <rbj@audioimagination.com> designed the filters with two poles. Refer to
// http://www.musicdsp.org/files/Audio-EQ-Cookbook.txt
//
// The filters with one pole use code with this notice: Copyright (c) 2000 Chris Bagwell <cbagwell@sprynet.com>

// Package filter has the effects that change the level of some frequencies with a small recursive filter.
package filter

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
)

// coefficients describe a filter. b multiplies the inputs, and a multiplies the outputs.
type coefficients struct{ b, a [3]float64 }

// biquad is a filter with the two inputs and the two outputs before this one.
type biquad struct {
	coefficients
	in    [2]int32
	out   [2]float64
	clips *int64
}

// start makes the processors for all channels.
//
// Parameters:
//   - c: the context.
func (f coefficients) start(c *effect.Context) []effect.Processor {
	scale := f.a[0]
	for i := range f.a {
		f.b[i] /= scale
		f.a[i] /= scale
	}
	return effect.PerChannel(c, func(int) effect.Processor { return &biquad{coefficients: f, clips: &c.Clips} })
}

// Flow implements [effect.Processor].
func (f *biquad) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out))
	in, out = in[:n], out[:n]
	b0, b1, b2, a1, a2 := f.b[0], f.b[1], f.b[2], f.a[1], f.a[2]
	i1, i2, o1, o2 := float64(f.in[0]), float64(f.in[1]), f.out[0], f.out[1]
	for i, v := range in {
		i0 := float64(v)
		o0 := float64(i0*b0) + float64(i1*b1) + float64(i2*b2) - float64(o1*a1) - float64(o2*a2)
		i2, i1 = i1, i0
		o2, o1 = o1, o0
		out[i] = effect.Round(o0, f.clips)
	}
	f.in, f.out = [2]int32{int32(i1), int32(i2)}, [2]float64{o1, o2}
	return n, n, nil
}

// direct is the effect "biquad", where the user gives the coefficients.
type direct struct{ coefficients }

// newDirect makes the effect "biquad".
func newDirect(args []string) (effect.Effect, error) {
	if len(args) != 6 {
		return nil, effect.ErrUsage
	}
	d := &direct{}
	for i, text := range args {
		value, err := effect.ParseNumber("coefficient", text)
		if err != nil {
			return nil, err
		}
		if i < 3 {
			d.b[i] = value
		} else {
			d.a[i-3] = value
		}
	}
	if d.a[0] == 0 {
		return nil, errors.New("the coefficient a0 must not be zero")
	}
	return d, nil
}

// Start implements [effect.Effect].
func (d *direct) Start(c *effect.Context) ([]effect.Processor, error) { return d.start(c), nil }

// widthType is the letter that tells how to read the width of a filter.
type widthType byte

const (
	widthHertz     widthType = 'h'
	widthKilohertz widthType = 'k'
	widthUnwarped  widthType = 'b' // In hertz, with an old formula.
	widthOctaves   widthType = 'o'
	widthQ         widthType = 'q'
	widthSlope     widthType = 's'
)

// shape contains the arguments of a filter, and the values that the designs need.
type shape struct {
	gain, frequency, width float64
	widthType              widthType
	design                 design

	// The method Start calculates these values.
	sin, cos  float64 // The sine and the cosine of the frequency.
	angle     float64 // The frequency, where pi is half of the sample rate.
	alpha     float64 // The width.
	amplitude float64 // The square root of the gain.
	rate      float64
	boost     float64 // The maximum gain of the filter.
}

// design calculates the coefficients of a filter. If active is false, the filter does not change the sound.
type design func(s *shape) (f coefficients, active bool, err error)

// layout gives the arguments of a filter that uses a [shape].
type layout struct {
	minimum, maximum       int // The number of arguments.
	frequency, width, gain int // The position of each argument.
	widthTypes             string
}

// The usual order of the arguments, and the order for the effects "bass" and "treble".
const (
	first = iota
	second
	third
)

// parse reads the arguments of a filter.
//
// Parameters:
//   - args: the arguments.
//   - usual: the values for the arguments that the user does not give.
func (l layout) parse(args []string, usual shape) (effect.Effect, error) {
	if len(args) < l.minimum || len(args) > l.maximum {
		return nil, effect.ErrUsage
	}
	s := usual
	if l.widthTypes != "" {
		s.widthType = widthType(l.widthTypes[0])
	}
	if len(args) > l.frequency {
		var rest string
		var err error
		if s.frequency, rest, err = effect.ParseFrequency(args[l.frequency]); err != nil {
			return nil, err
		}
		if s.frequency <= 0 || rest != "" {
			return nil, fmt.Errorf("the frequency %q is not correct", args[l.frequency])
		}
	}
	if len(args) > l.width {
		if err := s.parseWidth(args[l.width], l.widthTypes); err != nil {
			return nil, err
		}
	}
	if len(args) > l.gain {
		var err error
		if s.gain, err = effect.ParseNumber("gain", args[l.gain]); err != nil {
			return nil, err
		}
	}
	return &s, nil
}

// parseWidth reads the width of a filter with the letter of its type.
//
// Parameters:
//   - text: the argument.
//   - types: the permitted letters.
func (s *shape) parseWidth(text, types string) error {
	value, letter, ok := effect.ScanNumber(text)
	if !ok || len(letter) > 1 {
		return fmt.Errorf("the width %q is not correct", text)
	}
	if letter != "" {
		if !strings.Contains(types, letter) {
			return fmt.Errorf("the type of the width %q is not one of the letters %q", text, types)
		}
		s.widthType = widthType(letter[0])
	}
	if value <= 0 {
		return fmt.Errorf("the width %q must be more than zero", text)
	}
	if s.widthType == widthSlope && value > 1 {
		return fmt.Errorf("the slope %q must not be more than 1", text)
	}
	if s.widthType == widthKilohertz {
		value, s.widthType = value*1000, widthHertz
	}
	s.width = value
	return nil
}

// Start implements [effect.Effect].
func (s *shape) Start(c *effect.Context) ([]effect.Processor, error) {
	s.rate, s.boost = c.In.Rate, effect.FromDecibels(max(s.gain, 0))
	s.angle = 2 * math.Pi * s.frequency / s.rate
	if s.angle > math.Pi {
		return nil, errors.New("the frequency must be less than half of the sample rate")
	}
	s.prepare()
	f, active, err := s.design(s)
	if err != nil || !active {
		return nil, err
	}
	c.ReduceHeadroom(s.boost)
	return f.start(c), nil
}

// prepare calculates the values that depend on the frequency, the width and the gain.
func (s *shape) prepare() {
	s.sin, s.cos = libm.Sin(s.angle), libm.Cos(s.angle)
	a := libm.Exp(s.gain / 40 * math.Ln10)
	s.amplitude = a
	s.alpha = 0
	if s.width == 0 {
		return
	}
	switch s.widthType {
	case widthSlope:
		s.alpha = s.sin / 2 * math.Sqrt(float64((a+1/a)*(1/s.width-1))+2)
	case widthQ:
		s.alpha = s.sin / (2 * s.width)
	case widthOctaves:
		s.alpha = s.sin * math.Sinh(math.Ln2/2*s.width*s.angle/s.sin)
	case widthHertz:
		s.alpha = s.sin / (2 * s.frequency / s.width)
	case widthUnwarped:
		s.alpha = math.Tan(math.Pi * s.width / s.rate)
	}
}

// resonance returns the coefficients a, which most designs have in common.
//
// Parameters:
//   - alpha: the width.
func (s *shape) resonance(alpha float64) [3]float64 {
	return [3]float64{1 + alpha, -2 * s.cos, 1 - alpha}
}

// usualDesign makes a design from a function that calculates only the coefficients b.
//
// Parameters:
//   - b: the function.
func usualDesign(b func(s *shape) [3]float64) design {
	return func(s *shape) (coefficients, bool, error) {
		return coefficients{b(s), s.resonance(s.alpha)}, true, nil
	}
}

// These designs use the usual coefficients a. The comments give the transfer functions.
var (
	// H(s) = 1 / (s^2 + s/Q + 1)
	lowpass = usualDesign(func(s *shape) [3]float64 { return [3]float64{(1 - s.cos) / 2, 1 - s.cos, (1 - s.cos) / 2} })
	// H(s) = s^2 / (s^2 + s/Q + 1)
	highpass = usualDesign(func(s *shape) [3]float64 { return [3]float64{(1 + s.cos) / 2, -(1 + s.cos), (1 + s.cos) / 2} })
	// H(s) = s / (s^2 + s/Q + 1). The gain at the edges is constant, and the maximum gain is Q.
	bandpassSkirt = usualDesign(func(s *shape) [3]float64 { return [3]float64{s.sin / 2, 0, -s.sin / 2} })
	// H(s) = (s/Q) / (s^2 + s/Q + 1). The maximum gain is 0 dB.
	bandpass = usualDesign(func(s *shape) [3]float64 { return [3]float64{s.alpha, 0, -s.alpha} })
	// H(s) = (s^2 + 1) / (s^2 + s/Q + 1)
	notch = usualDesign(func(s *shape) [3]float64 { return [3]float64{1, -2 * s.cos, 1} })
	// H(s) = (s^2 - s/Q + 1) / (s^2 + s/Q + 1)
	allpass = usualDesign(func(s *shape) [3]float64 { return [3]float64{1 - s.alpha, -2 * s.cos, 1 + s.alpha} })
)

// peak is the design for an equalizer. H(s) = (s^2 + s*(A/Q) + 1) / (s^2 + s/(A*Q) + 1)
func peak(s *shape) (coefficients, bool, error) {
	up := float64(s.alpha * s.amplitude)
	b := [3]float64{1 + up, -2 * s.cos, 1 - up}
	return coefficients{b, s.resonance(s.alpha / s.amplitude)}, s.amplitude != 1, nil
}

// shelf calculates the coefficients for a gain above or below a frequency.
//
// Parameters:
//   - s: the arguments of the filter.
//   - cos: the cosine of the frequency for a gain below it, or its negative value for a gain above it.
func shelf(s *shape, cos float64) coefficients {
	a := s.amplitude
	plus, minus := a+1, a-1
	root := float64(2 * math.Sqrt(a) * s.alpha)
	plusCos, minusCos := float64(plus*cos), float64(minus*cos)
	return coefficients{
		b: [3]float64{a * (plus - minusCos + root), 2 * a * (minus - plusCos), a * (plus - minusCos - root)},
		a: [3]float64{plus + minusCos + root, -2 * (minus + plusCos), plus + minusCos - root},
	}
}

// lowShelf is the design for the effect "bass".
// H(s) = A * (s^2 + (sqrt(A)/Q)*s + A)/(A*s^2 + (sqrt(A)/Q)*s + 1)
func lowShelf(s *shape) (coefficients, bool, error) { return shelf(s, s.cos), s.amplitude != 1, nil }

// highShelf is the design for the effect "treble".
// H(s) = A * (A*s^2 + (sqrt(A)/Q)*s + 1)/(s^2 + (sqrt(A)/Q)*s + A)
func highShelf(s *shape) (coefficients, bool, error) {
	f := shelf(s, -s.cos)
	f.b[1], f.a[1] = -f.b[1], -f.a[1]
	return f, true, nil
}

// onePoleLow is a low-pass filter with one pole. It operates as a resistor and a capacitor.
func onePoleLow(s *shape) (coefficients, bool, error) {
	pole := libm.Exp(-s.angle)
	return coefficients{[3]float64{1 - pole}, [3]float64{1, -pole}}, true, nil
}

// onePoleHigh is a high-pass filter with one pole.
func onePoleHigh(s *shape) (coefficients, bool, error) {
	pole := libm.Exp(-s.angle)
	gain := (1 + pole) / 2
	return coefficients{[3]float64{gain, -gain}, [3]float64{1, -pole}}, true, nil
}

// onePolePhase changes only the phase. Tom Erbe made this experimental design.
func onePolePhase(s *shape) (coefficients, bool, error) {
	pole := libm.Exp(-s.angle)
	return coefficients{[3]float64{pole, -1}, [3]float64{1, -pole}}, true, nil
}

// twoPolePhase changes only the phase. Tom Erbe made this experimental design.
func twoPolePhase(s *shape) (coefficients, bool, error) {
	b := [3]float64{1 - s.sin, -2 * s.cos, 1 + s.sin}
	return coefficients{b, s.resonance(s.sin)}, true, nil
}

// deemphasis corrects the treble of old audio CDs and DAT tapes.
func deemphasis(s *shape) (coefficients, bool, error) {
	switch s.rate {
	case 44100:
		s.frequency, s.width, s.gain = 5283, 0.4845, -9.477
	case 48000:
		s.frequency, s.width, s.gain = 5356, 0.479, -9.62
	default:
		return coefficients{}, false, errors.New("the sample rate must be 44100 Hz (audio CD) or 48000 Hz (DAT)")
	}
	s.angle = 2 * math.Pi * s.frequency / s.rate
	s.prepare()
	return highShelf(s)
}

// roots contains the zeros and the poles of the RIAA curve for one sample rate.
type roots struct{ zeros, poles [2]float64 }

// The values are from http://www.dsprelated.com/showmessage/73300/3.php
var riaaRoots = map[int]roots{
	44100:  {[2]float64{-0.2014898, 0.9233820}, [2]float64{0.7083149, 0.9924091}},
	48000:  {[2]float64{-0.1766069, 0.9321590}, [2]float64{0.7396325, 0.9931330}},
	88200:  {[2]float64{-0.1168735, 0.9648312}, [2]float64{0.8590646, 0.9964002}},
	96000:  {[2]float64{-0.1141486, 0.9676817}, [2]float64{0.8699137, 0.9966946}},
	192000: {[2]float64{-0.1040610965, 0.9837523263}, [2]float64{0.9328992971, 0.9983633125}},
}

// polynomial returns the coefficients of the polynomial with two roots.
//
// Parameters:
//   - r: the roots.
func polynomial(r [2]float64) [3]float64 {
	return [3]float64{1, -r[0] - r[1], r[0] * r[1]}
}

// riaa corrects the sound of vinyl records. The level at 1 kHz does not change.
func riaa(s *shape) (coefficients, bool, error) {
	r, ok := riaaRoots[int(math.RoundToEven(s.rate))]
	if !ok {
		return coefficients{}, false, errors.New("the sample rate must be 44.1, 48, 88.2, 96 or 192 kHz")
	}
	f := coefficients{polynomial(r.zeros), polynomial(r.poles)}
	angle := 2 * math.Pi * 1000 / s.rate
	power := func(p [3]float64) float64 {
		re := p[0] + float64(p[1]*libm.Cos(-angle)) + float64(p[2]*libm.Cos(-2*angle))
		im := float64(p[1]*libm.Sin(-angle)) + float64(p[2]*libm.Sin(-2*angle))
		return float64(re*re) + float64(im*im)
	}
	gain := 1 / math.Sqrt(power(f.b)/power(f.a))
	for i := range f.b {
		f.b[i] *= gain
	}
	s.boost = (f.b[0] + f.b[1] + f.b[2]) / (f.a[0] + f.a[1] + f.a[2])
	return f, true, nil
}

func init() {
	// variants gives a design for each option of an effect. The empty option is for the usual design.
	type variants map[string]design
	create := func(l layout, usual shape, options variants) func([]string) (effect.Effect, error) {
		return func(args []string) (effect.Effect, error) {
			s := usual
			s.design = options[""]
			if len(args) > 0 && args[0] != "" && options[args[0]] != nil {
				s.design, args = options[args[0]], args[1:]
			}
			return l.parse(args, s)
		}
	}
	// SoX accepts a different number of arguments for the filters of "lowpass", "highpass" and "allpass" with one pole.
	phase := func(args []string) (effect.Effect, error) {
		if len(args) > 0 && (args[0] == "-1" || args[0] == "-2") {
			return create(layout{1, 1, first, second, third, "hkqo"}, shape{},
				variants{"-1": onePolePhase, "-2": twoPolePhase})(args)
		}
		return create(layout{2, 2, first, second, third, "hkqo"}, shape{}, variants{"": allpass})(args)
	}
	pass := func(one, two design) func([]string) (effect.Effect, error) {
		return func(args []string) (effect.Effect, error) {
			if len(args) > 0 && args[0] == "-1" {
				return create(layout{1, 1, first, second, third, ""}, shape{}, variants{"-1": one})(args)
			}
			return create(layout{1, 2, first, second, third, "qohk"}, shape{width: math.Sqrt(0.5)},
				variants{"": two, "-2": two})(args)
		}
	}
	tone := layout{1, 3, second, third, first, "shkqo"}

	effect.Register(
		&effect.Descriptor{Name: "biquad", Usage: "b0 b1 b2 a0 a1 a2", New: newDirect},
		&effect.Descriptor{Name: "highpass", Usage: "[-1|-2] frequency [width[q|o|h|k](0.707q)]", New: pass(onePoleHigh, highpass)},
		&effect.Descriptor{Name: "lowpass", Usage: "[-1|-2] frequency [width[q|o|h|k](0.707q)]", New: pass(onePoleLow, lowpass)},
		&effect.Descriptor{Name: "bandpass", Usage: "[-c] frequency width[h|k|q|o]",
			New: create(layout{2, 2, first, second, third, "hkqob"}, shape{}, variants{"": bandpass, "-c": bandpassSkirt})},
		&effect.Descriptor{Name: "bandreject", Usage: "frequency width[h|k|q|o]",
			New: create(layout{2, 2, first, second, third, "hkqob"}, shape{}, variants{"": notch})},
		&effect.Descriptor{Name: "allpass", Usage: "[-1|-2] frequency [width[h|k|q|o]]", New: phase},
		&effect.Descriptor{Name: "bass", Usage: "gain [frequency(100) [width[s|h|k|q|o](0.5s)]]",
			New: create(tone, shape{frequency: 100, width: 0.5}, variants{"": lowShelf})},
		&effect.Descriptor{Name: "treble", Usage: "gain [frequency(3000) [width[s|h|k|q|o](0.5s)]]",
			New: create(tone, shape{frequency: 3000, width: 0.5}, variants{"": highShelf})},
		&effect.Descriptor{Name: "equalizer", Usage: "frequency width[q|o|h|k] gain",
			New: create(layout{3, 3, first, second, third, "qohk"}, shape{}, variants{"": peak})},
		&effect.Descriptor{Name: "band", Usage: "[-n] frequency [width[h|k|q|o](frequency/2)]",
			New: create(layout{1, 2, first, second, third, "hkqo"}, shape{}, variants{"": resonator, "-n": noiseResonator})},
		&effect.Descriptor{Name: "deemph",
			New: create(layout{0, 0, first, second, third, "s"}, shape{}, variants{"": deemphasis})},
		&effect.Descriptor{Name: "riaa", New: create(layout{0, 0, first, second, third, "s"}, shape{}, variants{"": riaa})},
	)
}
