// Effect: dither/noise-shape   Copyright (c) 2008-9 robs@users.sourceforge.net
// Filters based on Audio Quality Of Digital Signal Processing by Stanley P. Lipshitz and others.
// dither
// Copyright (C) 2012-2013 Michael Niedermayer (michaelni@gmx.at)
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

// Ported to Go from libswresample/dither.c, dither_template.c and noise_shaping_data.c in FFmpeg 9.1.

package swresample

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// ditherer adds noise to samples before a conversion to a format with fewer bits.
type ditherer[T sample] struct {
	arithmetic *arithmetic[T]
	method     DitherMethod
	clip       bool // Keep the result in the range.
	scale      float64
	position   int // The next sample of the noise.
	count      int // The number of noise samples for each channel.

	noise       planes[T]       // For the simple methods.
	shapedNoise planes[float32] // For the methods with noise shaping.

	// These fields are for noise shaping. The errors of the last samples change the next sample.
	shaper       *shaper
	shapedScale  float32
	inverseScale float32
	errors       [][2 * shaperTaps]float32 // Two copies for each channel, so that a window is always contiguous.
	errorIndex   int
}

// ditherScale returns the value of one step of the output format in the internal format. It is zero if dither
// is not useful.
//
// Parameters:
//   - out, in: the output format and the internal format. Both are packed.
//   - o: the options.
func ditherScale(out, in avutil.SampleFormat, o *Options) float64 {
	bits := map[avutil.SampleFormat]int{avutil.SampleU8: 8, avutil.SampleS16: 16, avutil.SampleS32: 32}
	scale := 0.0
	switch {
	case bits[out] == 0:
	case in == avutil.SampleFloat || in == avutil.SampleDouble:
		scale = math.Ldexp(1, 1-bits[out])
	case bits[in] > bits[out], in == avutil.SampleS32 && out == avutil.SampleS32 && o.OutputSampleBits&31 != 0:
		scale = math.Ldexp(1, bits[in]-bits[out])
	}
	scale *= float64(o.DitherScale)
	if out == avutil.SampleS32 && o.OutputSampleBits != 0 {
		scale *= math.Ldexp(1, 32-o.OutputSampleBits)
	}
	return scale
}

// newDitherer makes a ditherer. The result is nil if dither is not necessary.
//
// Parameters:
//   - a: the operations for the samples.
//   - out: the output format.
//   - rate: the output rate.
//   - channels: the number of output channels.
//   - o: the options.
func newDitherer[T sample](a *arithmetic[T], out avutil.SampleFormat, rate, channels int, o *Options) (*ditherer[T], error) {
	d := &ditherer[T]{arithmetic: a, method: o.DitherMethod, noise: make(planes[T], channels)}
	if d.scale = ditherScale(out.Packed(), a.format, o); d.scale == 0 || d.method == DitherNone {
		return nil, nil
	}
	if d.method <= noiseShaping {
		return d, nil
	}
	if d.shaper = findShaper(d.method, rate); d.shaper == nil {
		// FFmpeg also uses a simple method if there is no filter for the rate.
		d.method = DitherTriangularHighPass
		return d, nil
	}
	// The sum of the noise and the errors must not go past the limits of the output.
	peak := libm.Exp(float64(d.shaper.gain)*math.Ln10*0.005) * 2 / math.Ldexp(1, 8*out.Size())
	d.shapedScale = float32(d.scale)
	d.inverseScale = float32(float64(float32(1/d.scale)) * (1 - peak))
	d.scale = 1
	d.shapedNoise = make(planes[float32], channels)
	d.errors = make([][2 * shaperTaps]float32, channels)
	return d, nil
}

// makeNoise calculates the noise for one channel. It is the same each time.
//
// Parameters:
//   - dst: the noise.
//   - channel: the number of the channel.
//   - method: the method.
//   - scale: the distance between two output values.
//   - convert: converts the noise to the type of the samples.
func makeNoise[T any](dst []T, channel int, method DitherMethod, scale float64, convert func(float64) T) {
	seed := uint32((12345678913579*uint64(channel) + 3141592) % 2718281828)
	random := func() float64 {
		seed = seed*1664525 + 1013904223
		return float64(seed) / math.MaxUint32
	}
	next := func() float64 {
		if method == DitherRectangular {
			return random() - 0.5
		}
		v := random()
		return v - random()
	}
	a, b := next(), next()
	for i := range dst {
		c := next()
		v := a
		if method == DitherTriangularHighPass {
			v = (-a + float64(2*b) - c) / math.Sqrt(6)
		}
		dst[i] = convert(v * scale)
		a, b = b, c
	}
}

// prepare makes sure that there is sufficient noise.
//
// Parameters:
//   - count: the number of samples.
func (d *ditherer[T]) prepare(count int) {
	if want := max(count, 1<<16); d.count < want {
		d.count = 2 * want
		for c := range d.noise {
			if d.shaper != nil {
				d.shapedNoise[c] = make([]float32, d.count)
				makeNoise(d.shapedNoise[c], c, d.method, d.scale, func(v float64) float32 { return float32(v) })
			} else {
				d.noise[c] = make([]T, d.count)
				makeNoise(d.noise[c], c, d.method, d.scale, d.arithmetic.noise)
			}
		}
	}
	if d.position+count > d.count {
		d.position = 0
	}
}

// apply adds the noise.
//
// Parameters:
//   - dst: the output. All channels already have the correct length. It can be the same as the input.
//   - src: the input.
func (d *ditherer[T]) apply(dst, src planes[T]) {
	count := len(src[0])
	d.prepare(count)
	index := d.errorIndex
	for c := range src {
		if d.shaper != nil {
			index = d.shape(dst[c], src[c], d.shapedNoise[c][d.position:], &d.errors[c])
		} else {
			d.arithmetic.dither(dst[c], src[c], d.noise[c][d.position:][:count], d.clip)
		}
	}
	d.errorIndex = index
	d.position += count
}

// shape adds the noise and the filtered errors to one channel.
//
// Parameters:
//   - dst, src: the output and the input.
//   - noise: the noise.
//   - errors: the errors of the last samples.
//
// The result is the new index for the errors.
func (d *ditherer[T]) shape(dst, src []T, noise []float32, errors *[2 * shaperTaps]float32) int {
	taps, index := d.shaper.taps, d.errorIndex
	k := &d.shaper.coefficients
	for i, v := range src {
		value := d.arithmetic.scaled(v, d.inverseScale)
		window := errors[index:]
		j := 0
		for ; j < taps-2; j += 4 {
			value -= float64(float32(k[j]*window[j]) + float32(k[j+1]*window[j+1]) +
				float32(k[j+2]*window[j+2]) + float32(k[j+3]*window[j+3]))
		}
		if j < taps {
			value -= float64(k[j] * window[j])
		}
		if index == 0 {
			index = taps
		}
		index--
		rounded := math.RoundToEven(value + float64(noise[i]))
		errors[index] = float32(rounded - value)
		errors[index+taps] = errors[index]
		dst[i] = d.arithmetic.clip(rounded * float64(d.shapedScale))
	}
	return index
}

// shaperTaps is the largest length of a noise shaping filter.
const shaperTaps = 20

// shaper is a filter that moves the noise to other frequencies.
type shaper struct {
	method       DitherMethod
	rate         int
	taps         int
	gain         int // In units of 0.1 dB.
	coefficients [shaperTaps]float32
}

// findShaper returns the filter for a rate, or nil.
//
// Parameters:
//   - method: the method.
//   - rate: the output rate. It can be 5% different from the rate of the filter.
func findShaper(method DitherMethod, rate int) *shaper {
	for i := range shapers {
		s := &shapers[i]
		if s.method == method && max(rate-s.rate, s.rate-rate)*20 <= s.rate {
			return s
		}
	}
	return nil
}

// shapers lists all noise shaping filters.
var shapers = []shaper{
	{DitherLipshitz, 44100, 5, 210, [shaperTaps]float32{
		2.033, -2.165, 1.959, -1.590,
		0.6149,
	}},
	{DitherFWeighted, 46000, 9, 276, [shaperTaps]float32{
		2.412, -3.370, 3.937, -4.174,
		3.353, -2.205, 1.281, -0.569,
		0.0847,
	}},
	{DitherModifiedEWeighted, 46000, 9, 160, [shaperTaps]float32{
		1.662, -1.263, 0.4827, -0.2913,
		0.1268, -0.1124, 0.03252, -0.01265,
		-0.03524,
	}},
	{DitherImprovedEWeighted, 46000, 9, 321, [shaperTaps]float32{
		2.847, -4.685, 6.214, -7.184,
		6.639, -5.032, 3.263, -1.632,
		0.4191,
	}},
	{DitherShibata, 48000, 16, 301, [shaperTaps]float32{
		2.8720729351043701172, -5.0413231849670410156, 6.2442994117736816406, -5.8483986854553222656,
		3.7067542076110839844, -1.0495119094848632812, -1.1830236911773681641, 2.1126792430877685547,
		-1.9094531536102294922, 0.99913084506988525391, -0.17090806365013122559, -0.32615602016448974609,
		0.39127644896507263184, -0.26876461505889892578, 0.097676105797290802002, -0.023473845794796943665,
	}},
	{DitherShibata, 44100, 20, 333, [shaperTaps]float32{
		2.6773197650909423828, -4.8308925628662109375, 6.570110321044921875, -7.4572014808654785156,
		6.7263274192810058594, -4.8481650352478027344, 2.0412089824676513672, 0.7006359100341796875,
		-2.9537565708160400391, 4.0800385475158691406, -4.1845216751098632812, 3.3311812877655029297,
		-2.1179926395416259766, 0.879302978515625, -0.031759146600961685181, -0.42382788658142089844,
		0.47882103919982910156, -0.35490813851356506348, 0.17496839165687561035, -0.060908168554306030273,
	}},
	{DitherShibata, 37800, 16, 240, [shaperTaps]float32{
		1.6335992813110351562, -2.2615492343902587891, 2.4077029228210449219, -2.6341717243194580078,
		2.1440362930297851562, -1.8153258562088012695, 1.0816224813461303711, -0.70302653312683105469,
		0.15991993248462677002, 0.041549518704414367676, -0.29416576027870178223, 0.2518316805362701416,
		-0.27766478061676025391, 0.15785403549671173096, -0.10165894031524658203, 0.016833892092108726501,
	}},
	{DitherShibata, 32000, 20, 240, [shaperTaps]float32{
		0.82118552923202515, -1.0063692331314087, 0.62341964244842529, -1.0447187423706055,
		0.64532512426376343, -0.87615132331848145, 0.52219754457473755, -0.67434263229370117,
		0.44954317808151245, -0.52557498216629028, 0.34567299485206604, -0.39618203043937683,
		0.26791760325431824, -0.28936097025871277, 0.1883765310049057, -0.19097308814525604,
		0.10431359708309174, -0.10633844882249832, 0.046832218766212463, -0.039653312414884567,
	}},
	{DitherShibata, 22050, 20, 240, [shaperTaps]float32{
		0.056581053882837296, -0.56956905126571655, -0.40727734565734863, -0.33870288729667664,
		-0.29810553789138794, -0.19039161503314972, -0.16510021686553955, -0.13468159735202789,
		-0.096633769571781158, -0.081049129366874695, -0.064953058958053589, -0.054459091275930405,
		-0.043378707021474838, -0.03660014271736145, -0.026256965473294258, -0.018786206841468811,
		-0.013387725688517094, -0.0090983230620622635, -0.0026585909072309732, -0.00042083300650119781,
	}},
	{DitherShibata, 16000, 20, 240, [shaperTaps]float32{
		-0.37251132726669312, -0.81423574686050415, -0.55010956525802612, -0.47405767440795898,
		-0.32624706625938416, -0.3161766529083252, -0.2286367267370224, -0.22916607558727264,
		-0.19565616548061371, -0.18160104751586914, -0.15423151850700378, -0.14104481041431427,
		-0.11844276636838913, -0.097583092749118805, -0.076493598520755768, -0.068106919527053833,
		-0.041881654411554337, -0.036922425031661987, -0.019364040344953537, -0.014994367957115173,
	}},
	{DitherShibata, 11025, 20, 240, [shaperTaps]float32{
		-0.9264228343963623, -0.98695987462997437, -0.631156325340271, -0.51966935396194458,
		-0.39738872647285461, -0.35679301619529724, -0.29720726609230042, -0.26310476660728455,
		-0.21719355881214142, -0.18561814725399017, -0.15404847264289856, -0.12687471508979797,
		-0.10339745879173279, -0.083688631653785706, -0.05875682458281517, -0.046893671154975891,
		-0.027950936928391457, -0.020740609616041183, -0.009366452693939209, -0.0060260160826146603,
	}},
	{DitherShibata, 8000, 20, 240, [shaperTaps]float32{
		-1.202863335609436, -0.94103097915649414, -0.67878556251525879, -0.57650017738342285,
		-0.50004476308822632, -0.44349345564842224, -0.37833768129348755, -0.34028723835945129,
		-0.29413089156150818, -0.24994957447052002, -0.21715600788593292, -0.18792112171649933,
		-0.15268312394618988, -0.12135542929172516, -0.099610626697540283, -0.075273610651493073,
		-0.048787496984004974, -0.042586319148540497, -0.028991291299462318, -0.011869125068187714,
	}},
	{DitherLowShibata, 48000, 16, 250, [shaperTaps]float32{
		2.3925774097442626953, -3.4350297451019287109, 3.1853709220886230469, -1.8117271661758422852,
		-0.20124770700931549072, 1.4759907722473144531, -1.7210904359817504883, 0.97746700048446655273,
		-0.13790138065814971924, -0.38185903429985046387, 0.27421241998672485352, 0.066584214568138122559,
		-0.35223302245140075684, 0.37672343850135803223, -0.23964276909828186035, 0.068674825131893157959,
	}},
	{DitherLowShibata, 44100, 15, 250, [shaperTaps]float32{
		2.0833916664123535156, -3.0418450832366943359, 3.2047898769378662109, -2.7571926116943359375,
		1.4978630542755126953, -0.3427594602108001709, -0.71733748912811279297, 1.0737057924270629883,
		-1.0225815773010253906, 0.56649994850158691406, -0.20968692004680633545, -0.065378531813621520996,
		0.10322438180446624756, -0.067442022264003753662, -0.00495197344571352005,
	}},
	{DitherHighShibata, 44100, 20, 383, [shaperTaps]float32{
		3.0259189605712890625, -6.0268716812133789062, 9.195003509521484375, -11.824929237365722656,
		12.767142295837402344, -11.917946815490722656, 9.1739168167114257812, -5.3712320327758789062,
		1.1393624544143676758, 2.4484779834747314453, -4.9719839096069335938, 6.0392003059387207031,
		-5.9359521865844726562, 4.903278350830078125, -3.5527443885803222656, 2.1909697055816650391,
		-1.1672389507293701172, 0.4903914332389831543, -0.16519790887832641602, 0.023217858746647834778,
	}},
}
