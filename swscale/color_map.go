// the conversion between displays with different colors and different light
// Copyright (C) 2024 Niklas Haas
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

// Ported to Go from libswscale/cms.c and libswscale/lut3d.c in FFmpeg 9.1.

package swscale

import (
	"math"
	"sync"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// These values change the appearance of the output.
const (
	kneeLow, kneeHigh, kneeDefault = 0.10, 0.80, 0.40 // The limits of the knee point of the tone curve.
	perceptualAdaptation           = 0.40             // The effect of the target on the average brightness.
	perceptualDeadZone             = 0.30             // Colors below this saturation do not change.
	perceptualContrast             = 0.50
	perceptualStrength             = 0.80 // The effect of the conversion of the saturation.
	slopeTuning, slopeOffset       = 1.50, 0.20
	softClipKnee                   = 0.70
	clipGamma                      = 1.80
	largestStep                    = float32(5e-5) // The precision of the searches.
)

// ipt is a color as the brightness I and the two colors P and T. The model agrees with the eye: an equal distance is an
// equal difference.
type ipt struct{ i, p, t float32 }

// saturation returns the distance from gray.
func (v ipt) saturation() float32 {
	return float32(math.Sqrt(float64(float32(v.p*v.p) + float32(v.t*v.t))))
}

// hue returns the hue as an angle.
func (v ipt) hue() float32 { return float32(math.Atan2(float64(v.t), float64(v.p))) }

// hueVector is the unit vector of a hue. A search calculates it one time only.
type hueVector struct{ p, t float32 }

// newHueVector makes the vector.
//
// Parameters:
//   - hue: the hue.
func newHueVector(hue float32) hueVector {
	sin, cos := math.Sincos(float64(hue))
	return hueVector{float32(cos), float32(sin)}
}

// color returns a color with the hue.
//
// Parameters:
//   - i, c: the brightness and the saturation.
func (d hueVector) color(i, c float32) ipt { return ipt{i, c * d.p, c * d.t} }

// cones converts a color to the light that the eye measures, with the perceptual quantizer.
func (v ipt) cones() [3]float32 {
	return [3]float32{
		v.i + float32(0.0975689*v.p) + float32(0.205226*v.t), v.i - float32(0.1138760*v.p) + float32(0.133217*v.t), v.i + float32(0.0326151*v.p) - float32(0.676887*v.t),
	}
}

// light converts a color to red, green and blue light.
//
// Parameters:
//   - m: the matrix from the light that the eye measures.
func (v ipt) light(m *matrix3) [3]float32 {
	c := v.cones()
	return m.apply([3]float32{pqLight(c[0]), pqLight(c[1]), pqLight(c[2])})
}

// toIPT is the inverse of [ipt.light].
//
// Parameters:
//   - light: the light.
//   - m: the matrix to the light that the eye measures.
func toIPT(light [3]float32, m *matrix3) ipt {
	c := m.apply(light)
	l, s := pqValue(c[0]), pqValue(c[2])
	n := pqValue(c[1])
	return ipt{float32(0.4000*l) + float32(0.4000*n) + float32(0.2000*s), float32(4.4550*l) - float32(4.8510*n) + float32(0.3960*s), float32(0.8056*l) + float32(0.3572*n) - float32(1.1628*s)}
}

// screen describes a display.
type screen struct {
	display       avutil.Display
	toCones       matrix3
	fromCones     matrix3
	white         avutil.Chromaticity
	lowest, peak  float32 // The brightness of black and white.
	black, bright float32 // The light of black and white.
}

// newScreen makes the display for color properties.
//
// Parameters:
//   - c: the color properties. The primaries and the transfer function must be known.
func newScreen(c avutil.Color) screen {
	bright := float32(203)
	switch c.Transfer {
	case avutil.TransferSMPTE2084:
		bright = 10000
	case avutil.TransferAribStdB67:
		bright = 1000
	}
	gamut, _ := c.Primaries.Gamut()
	s := screen{white: gamut.White, toCones: lightToCones(gamut), bright: bright, lowest: pqValue(0), peak: pqValue(bright)}
	s.display, _ = c.Transfer.Display(float64(bright), 0)
	s.fromCones = s.toCones.inverse()
	return s
}

// shows tells if the display can show a color.
//
// Parameters:
//   - v: the color.
func (s *screen) shows(v ipt) bool {
	c := v.cones()
	for i := range c {
		if c[i] < s.lowest || c[i] > s.peak {
			return false
		}
		c[i] = pqLight(c[i])
	}
	low, high := s.black-1e-4, s.bright+1e-2
	for _, v := range s.fromCones.apply(c) {
		if !(v >= low && v <= high) {
			return false
		}
	}
	return true
}

// desaturate finds the largest saturation that the display can show.
//
// Parameters:
//   - i, d: the brightness and the hue.
//   - low, high: the limits of the saturation.
func (s *screen) desaturate(i float32, d hueVector, low, high float32) float32 {
	if i <= s.lowest || i >= s.peak {
		return 0
	}
	for step := i * largestStep; ; {
		c := (low + high) / 2
		if s.shows(d.color(i, c)) {
			low = c
		} else {
			high = c
		}
		if !(high-low > step) {
			return (low + high) / 2
		}
	}
}

// saturate finds the color with the largest saturation that the display can show. It returns the brightness and the
// saturation.
//
// Parameters:
//   - hue: the hue.
func (s *screen) saturate(hue float32) (brightness, saturation float32) {
	const ratio, square = float32(0.6180339887498948), float32(0.38196601125010515) // Of the golden section.
	type point struct{ i, c float32 }
	d := newHueVector(hue)
	low, high := point{i: s.lowest}, point{i: s.peak}
	size := high.i - low.i
	at := func(i, least float32) point {
		return point{min(max(i, s.lowest), s.peak), s.desaturate(i, d, least, 0.5)}
	}
	a, b := at(low.i+float32(square*size), 0), at(low.i+float32(ratio*size), 0)
	for size > largestStep {
		size *= ratio
		if a.c > b.c {
			high, b = b, a
			a = at(low.i+float32(square*size), low.c-largestStep)
		} else {
			low, a = a, b
			b = at(low.i+float32(ratio*size), high.c-largestStep)
		}
	}
	if a.c > b.c {
		return a.i, a.c
	}
	return b.i, b.c
}

// clip moves a color along a curve until the display can show it.
//
// Parameters:
//   - v: the color.
//   - hue: the hue of the color before the conversion of the brightness.
func (s *screen) clip(v ipt, hue float32) ipt {
	if v.i <= s.lowest {
		return ipt{i: s.lowest}
	}
	if s.shows(v) {
		return v
	}
	c, d := v.saturation(), newHueVector(v.hue())
	peak, peakSaturation := s.saturate(hue)
	// Dark colors and gray colors use a smaller exponent. Thus noise does not become brighter.
	relative := max((v.i-s.lowest)/(peak-s.lowest), 0)
	gamma := clipGamma * pow32(relative, 3) * min(c/peakSaturation, 1)
	at := func(x float32) ipt { return d.color(peak+float32((v.i-peak)*pow32(x, gamma)), c*x) }
	low, high, x := float32(0), float32(1), float32(0.5)
	for step := max(v.i*largestStep, 1e-7); ; {
		if s.shows(at(x)) {
			low = x
		} else {
			high = x
		}
		x = (low + high) / 2
		if !(high-low > step) {
			return at(x)
		}
	}
}

// softClip reduces light that is too strong for the display. It does not change weak light.
//
// Parameters:
//   - v: the light.
//   - source, target: the largest light before and after the reduction.
func softClip(v, source, target float32) float32 {
	const j = float32(softClipKnee)
	peak := source / target
	x := min(v/target, peak)
	if x <= j || peak <= 1 {
		return v
	}
	a := -j * j * (peak - 1) / (j*j - 2*j + peak)
	b := (j*j - float32(2*j*peak) + peak) / max(1e-6, peak-1)
	scale := (float32(b*b) + float32(2*b*j) + j*j) / (b - a)
	return scale * (x + a) / (x + b) * target
}

// toneCurve converts the brightness of one display to the brightness of another display.
type toneCurve struct {
	perceptual    bool
	below         [2]float32 // The polynomial for a brightness that is less than the knee point.
	above         [3]float32 // The polynomial for all other values.
	knee, kneeOut float32
	scale, offset float32 // The line for the other intents.
}

// newToneCurve makes the curve.
//
// Parameters:
//   - src, dst: the displays.
//   - intent: the method.
func newToneCurve(src, dst *screen, intent Intent) (t toneCurve) {
	switch intent {
	case IntentPerceptual:
		t.perceptual = true
		t.setKnee(src, dst)
	case IntentSaturation:
		t.scale = (dst.peak - dst.lowest) / (src.peak - src.lowest)
		t.offset = dst.lowest - float32(src.lowest*t.scale)
	case IntentRelativeColorimetric:
		t.scale = src.peak / (src.peak - src.lowest) / (dst.peak / (dst.peak - dst.lowest))
		t.offset = dst.lowest - float32(src.lowest*t.scale)
	default:
		t.scale = 1
	}
	return t
}

// setKnee calculates the two polynomials of the perceptual curve. They have the same slope at the knee point.
//
// Parameters:
//   - src, dst: the displays.
func (t *toneCurve) setKnee(src, dst *screen) {
	limit := func(v float32, s *screen) float32 {
		return min(max(v, blend(s.lowest, s.peak, kneeLow)), blend(s.lowest, s.peak, kneeHigh))
	}
	t.knee = limit(blend(src.lowest, src.peak, kneeDefault), src)
	target := (t.knee - src.lowest) / (src.peak - src.lowest)
	adapted := blend(dst.lowest, dst.peak, target)
	tuning := smoothStep(kneeHigh, kneeDefault, target) * smoothStep(kneeLow, kneeDefault, target)
	t.kneeOut = limit(blend(t.knee, adapted, blend(1, perceptualAdaptation, tuning)), dst)

	slope := (t.kneeOut - dst.lowest) / (t.knee - src.lowest)
	ratio := min(max(slopeTuning*(src.peak/dst.peak-1), slopeOffset), 1+slopeOffset)
	slope = pow32(slope, (1-perceptualContrast)*ratio)
	low, high := src.lowest-t.knee, src.peak-t.knee
	lowOut, highOut := dst.lowest-t.kneeOut, dst.peak-t.kneeOut
	t.below = [2]float32{(lowOut - float32(slope*low)) / (low * low), slope}
	square := 2 * high * high
	t.above = [3]float32{(float32(slope*high) - highOut) / (high * square), -3 * (float32(slope*high) - highOut) / square, slope}
}

// apply converts the brightness of a color. It also reduces the saturation if the brightness changes much.
//
// Parameters:
//   - v: the color.
func (t *toneCurve) apply(v ipt) ipt {
	i := v.i
	if t.perceptual {
		if i -= t.knee; i > 0 {
			i = (float32((float32(t.above[0]*i)+t.above[1])*i) + t.above[2]) * i
		} else {
			i = (float32(t.below[0]*i) + t.below[1]) * i
		}
		i += t.kneeOut
	} else {
		i = float32(t.scale*i) + t.offset
	}
	size := func(i float32) float32 { return (float32((i-6)*i) + 9) * i } // The approximate range of colors for a brightness.
	scale := smaller(v.i/i, size(i)/size(v.i))
	return ipt{i, v.p * scale, v.t * scale}
}

// smaller returns the smaller value. If one value is not a number, the result is the other value.
func smaller(a, b float32) float32 {
	if a < b || b != b {
		return a
	}
	return b
}

// colorMapper converts colors from one display to another display.
type colorMapper struct {
	src, dst screen
	middle   screen // The source with the brightness of the output.
	curve    toneCurve
	intent   Intent
	white    matrix3 // The change of the white point for the absolute intent.
}

// newColorMapper makes a mapper.
//
// Parameters:
//   - from, to: the color properties.
//   - intent: the method.
func newColorMapper(from, to avutil.Color, intent Intent) *colorMapper {
	m := &colorMapper{src: newScreen(from), dst: newScreen(to), intent: intent}
	m.curve = newToneCurve(&m.src, &m.dst, intent)
	m.middle = m.src
	m.middle.black, m.middle.bright = m.dst.black, m.dst.bright
	m.middle.lowest, m.middle.peak = m.dst.lowest, m.dst.peak
	gamut, _ := to.Primaries.Gamut()
	m.white = whiteChange(gamut, m.dst.white, m.src.white)
	return m
}

// adapt changes a color so that the output can show it.
//
// Parameters:
//   - v: the color, with the brightness of the output.
//   - hue: the hue of the color in the source.
func (m *colorMapper) adapt(v ipt, hue float32) ipt {
	switch m.intent {
	case IntentPerceptual:
		return m.perceptual(v, hue)
	case IntentSaturation:
		return toIPT(v.light(&m.middle.fromCones), &m.dst.toCones)
	case IntentAbsoluteColorimetric:
		v = toIPT(m.white.apply(v.light(&m.dst.fromCones)), &m.dst.toCones)
	}
	return m.dst.clip(v, hue)
}

// perceptual is [colorMapper.adapt] for the perceptual intent.
//
// Parameters: refer to [colorMapper.adapt].
func (m *colorMapper) perceptual(v ipt, hue float32) ipt {
	mapped := toIPT(v.light(&m.middle.fromCones), &m.dst.toCones)
	_, before := m.middle.saturate(hue)
	_, after := m.dst.saturate(hue)
	k := smoothStep(perceptualDeadZone, 1, v.saturation()/max(before, after)) * perceptualStrength
	v = ipt{blend(v.i, mapped.i, k), blend(v.p, mapped.p, k), blend(v.t, mapped.t, k)}
	light := v.light(&m.dst.fromCones)
	peak := max(light[0], light[1], light[2])
	for i := range light {
		light[i] = max(softClip(light[i], peak, m.dst.bright), m.dst.black)
	}
	return toIPT(light, &m.dst.toCones)
}

// convert converts the values of one color.
//
// Parameters:
//   - values: red, green and blue, from 0 to 1.
func (m *colorMapper) convert(values [3]float64) (out [3]uint16) {
	m.src.display.Light(&values)
	v := toIPT([3]float32{float32(values[0]), float32(values[1]), float32(values[2])}, &m.src.toCones)
	light := m.adapt(m.curve.apply(v), v.hue()).light(&m.dst.fromCones)
	values = [3]float64{float64(light[0]), float64(light[1]), float64(light[2])}
	m.dst.display.Values(&values)
	for i, v := range values {
		if scaled := float32(float32(v)*math.MaxUint16) + 0.5; scaled > 0 { // This is false if v is not a number.
			out[i] = uint16(min(scaled, math.MaxUint16))
		}
	}
	return out
}

const (
	cubeBits     = 6
	cubeSize     = 1<<cubeBits + 1
	cubeFraction = 16 - cubeBits
)

// colorCube is a table with the output color for some values of red, green and blue. The step calculates the other
// colors from the nearest entries. The index of red changes first, and then the index of green.
type colorCube [cubeSize * cubeSize * cubeSize][3]uint16

// cubeKey has the properties that change a table.
type cubeKey struct {
	fromPrimaries, toPrimaries avutil.ColorPrimaries
	fromTransfer, toTransfer   avutil.ColorTransfer
	intent                     Intent
}

// lastCube is the last table. The two fields of a frame, and most of the streams of a program, use the same one.
var lastCube struct {
	sync.Mutex
	key  cubeKey
	cube *colorCube
}

// cubeFor returns the table for a conversion.
//
// Parameters:
//   - from, to: the color properties.
//   - intent: the method.
//   - workers: the number of goroutines that calculate the table.
func cubeFor(from, to avutil.Color, intent Intent, workers int) *colorCube {
	key := cubeKey{from.Primaries, to.Primaries, from.Transfer, to.Transfer, intent}
	lastCube.Lock()
	defer lastCube.Unlock()
	if lastCube.cube == nil || lastCube.key != key {
		lastCube.key, lastCube.cube = key, newColorCube(newColorMapper(from, to, intent), workers)
	}
	return lastCube.cube
}

// newColorCube calculates the table.
//
// Parameters:
//   - m: the conversion.
//   - workers: the number of goroutines.
func newColorCube(m *colorMapper, workers int) *colorCube {
	cube := &colorCube{}
	const scale = 1 / float32(cubeSize-1)
	var group sync.WaitGroup
	for first := range min(workers, cubeSize) {
		group.Go(func() {
			for blue := first; blue < cubeSize; blue += workers {
				entries := cube[blue*cubeSize*cubeSize:]
				for green := range cubeSize {
					for red := range cubeSize {
						entries[green*cubeSize+red] = m.convert([3]float64{
							float64(scale * float32(red)), float64(scale * float32(green)), float64(scale * float32(blue)),
						})
					}
				}
			}
		})
	}
	group.Wait()
	return cube
}

// lookup calculates the color for red, green and blue values of 16 bits.
//
// Parameters:
//   - r, g, b: the values.
func (c *colorCube) lookup(r, g, b uint16) [3]uint16 {
	// The path goes from the nearest darker entry to the opposite corner. The largest fraction is the first direction.
	type direction struct{ distance, fraction int }
	const mask = 1<<cubeFraction - 1
	first, second := direction{1, int(r & mask)}, direction{cubeSize, int(g & mask)}
	third := direction{cubeSize * cubeSize, int(b & mask)}
	if first.fraction <= second.fraction {
		first, second = second, first
	}
	if second.fraction <= third.fraction {
		second, third = third, second
	}
	if first.fraction <= second.fraction {
		first, second = second, first
	}
	at := int(r>>cubeFraction) + cubeSize*int(g>>cubeFraction) + cubeSize*cubeSize*int(b>>cubeFraction)
	c0, w0 := &c[at], 1<<cubeFraction-first.fraction
	at += first.distance
	c1, w1 := &c[at], first.fraction-second.fraction
	at += second.distance
	c2, w2 := &c[at], second.fraction-third.fraction
	c3, w3 := &c[at+third.distance], third.fraction
	return [3]uint16{
		uint16((w0*int(c0[0]) + w1*int(c1[0]) + w2*int(c2[0]) + w3*int(c3[0])) >> cubeFraction),
		uint16((w0*int(c0[1]) + w1*int(c1[1]) + w2*int(c2[1]) + w3*int(c3[1])) >> cubeFraction),
		uint16((w0*int(c0[2]) + w1*int(c1[2]) + w2*int(c2[2]) + w3*int(c3[2])) >> cubeFraction),
	}
}

// cubeStep converts the colors of a picture with the format RGBA64 and the byte order of the machine.
//
// Parameters:
//   - c: the table.
func cubeStep(c *colorCube) step {
	return rowStep(func(dst, src []byte, width int) {
		in, out := avutil.View[uint16](src), avutil.View[uint16](dst)
		for x := range width {
			p, q := (*[4]uint16)(in[4*x:]), (*[4]uint16)(out[4*x:])
			v := c.lookup(p[0], p[1], p[2])
			q[0], q[1], q[2], q[3] = v[0], v[1], v[2], p[3]
		}
	})
}
