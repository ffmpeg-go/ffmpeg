// Tests for the effect dolbysr
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License version 2
// as published by the Free Software Foundation.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

package typesr_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/sox/dolby/internal/tapetest"
	"github.com/avsuite-go/ffmpeg/sox/dolby/typesr"
)

// The numbers in these tests come from the figures of R. Dolby, "The Spectral Recording Process", 1987. The accuracy of a value is
// approximately 0.3 dB for figure 12, and 0.5 dB for the figures 14 to 16.

// frequencies are the columns of response, in Hz.
var frequencies = []float64{25, 50, 95, 200, 400, 800, 2000, 5000, 10000, 16000}

// response is the boost in dB for a sine wave at each level, from figure 12.
var response = map[float64][]float64{
	-70: {6.1, 14.2, 16.8, 17.6, 20.0, 22.9, 24.7, 24.8, 24.1, 19.0},
	-60: {6.3, 14.2, 16.6, 17.5, 20.1, 22.6, 23.8, 23.8, 23.0, 18.6},
	-50: {6.4, 14.0, 16.1, 17.5, 19.4, 20.3, 20.5, 20.0, 18.6, 15.8},
	-40: {6.0, 11.2, 12.2, 13.9, 15.8, 16.3, 15.9, 14.7, 12.7, 9.9},
	-30: {3.1, 6.8, 8.2, 9.9, 11.0, 11.2, 11.1, 9.9, 7.4, 3.6},
	-20: {-0.9, 1.7, 3.2, 5.2, 6.3, 6.8, 6.7, 5.1, 2.0, -2.4},
	-10: {-5.9, -1.6, 0.5, 1.8, 2.4, 2.5, 2.5, 1.3, -2.4, -7.2},
	0:   {-9.0, -3.3, -1.1, -0.2, 0.1, 0.0, 0.0, -0.5, -4.3, -8.9},
}

// beside is the boost in dB for a quiet sine wave at the same time as a loud one, from the figures 14 to 16.
var beside = map[tapetest.Tone]map[float64]float64{
	{Frequency: 200, Level: -40}: {50: 12.9, 95: 14.0, 500: 17.4, 800: 20.2, 1000: 21.2, 2000: 23.2, 4000: 23.8, 8000: 24.1},
	{Frequency: 200, Level: -20}: {50: 8.4, 95: 7.1, 500: 11.5, 800: 15.9, 1000: 18.0, 2000: 22.1, 4000: 23.4},
	{Frequency: 200, Level: 0}:   {50: 2.0, 95: -0.2, 500: 5.8, 800: 11.4, 1000: 13.9, 2000: 20.1, 4000: 22.6},
	{Frequency: 800, Level: -40}: {
		50: 13.2, 95: 15.4, 200: 15.6, 500: 15.5, 1000: 16.7,
		2000: 19.6, 4000: 22.2, 8000: 22.8, 14000: 19.7,
	},
	{Frequency: 800, Level: -20}: {
		50: 13.2, 95: 14.4, 200: 12.3, 500: 7.9, 1000: 7.4,
		2000: 11.8, 4000: 17.6, 8000: 20.8, 14000: 18.9,
	},
	{Frequency: 800, Level: 0}: {50: 12.4, 95: 11.9, 200: 6.6, 500: 0.6, 1000: 0.4, 2000: 4.5, 4000: 12.7, 8000: 18.7, 14000: 17.8},
	{Frequency: 3000, Level: -40}: {
		50: 13.2, 200: 15.8, 500: 15.8, 800: 15.7, 1000: 15.5,
		2000: 14.7, 4000: 14.9, 8000: 17.1, 14000: 16.2,
	},
	{Frequency: 3000, Level: -20}: {
		50: 13.2, 200: 15.8, 500: 14.2, 800: 12.1, 1000: 10.8,
		2000: 7.2, 4000: 6.2, 8000: 8.9, 14000: 9.9,
	},
	{Frequency: 3000, Level: 0}: {50: 13.2, 200: 15.2, 500: 11.7, 800: 8.1, 1000: 6.1, 2000: 0.5, 4000: -0.5, 8000: 1.9, 14000: 3.5},
}

// rates are the sample rates for the comparison with the figures.
var rates = []int{44100, 48000, 96000}

// TestEncoder compares the response of the encoder with figure 12.
func TestEncoder(t *testing.T) {
	var points []tapetest.Point
	for level, boosts := range response {
		for i, boost := range boosts {
			tolerance := 2.
			if frequencies[i] > 10000 {
				tolerance = 3 // At these frequencies, the filters are not the same as the analog filters for all sample rates.
			}
			points = append(points, tapetest.Point{Frequency: frequencies[i], Level: level, Boost: boost, Tolerance: tolerance})
		}
	}
	tapetest.CheckEncoder(t, "dolbysr", rates, points)
}

// TestModulationControl compares the response beside a loud sound with the figures 14 to 16. At most frequencies, a loud sound must
// not decrease the noise reduction much.
func TestModulationControl(t *testing.T) {
	var points []tapetest.Point
	for tone, boosts := range beside {
		for frequency, boost := range boosts {
			// No harmonic of the loud sound has this frequency.
			points = append(points, tapetest.Point{Frequency: frequency + 7.5, Level: -80, Boost: boost, Tolerance: 3.2, Beside: tone})
		}
	}
	tapetest.CheckEncoder(t, "dolbysr", rates[1:], points)
}

// TestService compares the effect with the values that a technician must measure in a Dolby 363, from page 7-2 of its manual. The
// tolerances are those of the manual.
func TestService(t *testing.T) {
	const level = -24
	encoder := tapetest.Curve(level, .3, map[float64]float64{80: 5, 800: 9.1, 8000: 5.5})
	decoder := tapetest.Curve(level, .9, map[float64]float64{80: -9.9, 800: -17.1, 8000: -10.1})
	t.Run("encoder", func(t *testing.T) { tapetest.CheckEncoder(t, "dolbysr", rates, encoder) })
	t.Run("decoder", func(t *testing.T) { tapetest.CheckResponse(t, "dolbysr", rates, decoder) })
}

// TestOvershoot checks that the control follows a sudden sound at the reference level in less than 1 ms. The paper does not give
// limits. These limits prevent only a change for the worse.
func TestOvershoot(t *testing.T) {
	tapetest.CheckOvershoot(t, typesr.System, map[float64]float64{50: 2, 200: 4, 850: 7, 3000: 5, 10000: 2})
}

// TestInverse checks that the decoder is the exact opposite of the encoder, also for very loud sounds.
func TestInverse(t *testing.T) { tapetest.CheckInverse(t, typesr.System) }

// TestDecoder checks the effect for the decoder.
func TestDecoder(t *testing.T) { tapetest.CheckDecoder(t, "dolbysr", 1./16) }

// TestNoise checks the noise reduction.
func TestNoise(t *testing.T) { tapetest.CheckNoise(t, "dolbysr", 14) }

// TestArguments checks the arguments and the size of the buffers.
func TestArguments(t *testing.T) { tapetest.CheckArguments(t, "dolbysr") }

// BenchmarkEffect measures the encoder and the decoder.
func BenchmarkEffect(b *testing.B) { tapetest.Benchmark(b, "dolbysr") }
