// Tests for the effect dolbys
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

package types_test

import (
	"math"
	"testing"

	"github.com/ffmpeg-go/ffmpeg/sox/dolby/internal/compander"
	"github.com/ffmpeg-go/ffmpeg/sox/dolby/internal/tapetest"
	"github.com/ffmpeg-go/ffmpeg/sox/dolby/types"
)

// The numbers in these tests come from the figures of S. Cossette, "A New Analog Recording Process for Use with Consumer Recording
// Formats", 1990. The accuracy of a value is approximately 0.1 dB for figure 16, and 0.3 dB for figure 19.

// frequencies are the columns of response, in Hz.
var frequencies = []float64{25, 50, 95, 200, 400, 1000, 2500, 6300, 10000, 16000}

// response is the boost in dB for a sine wave at each level, from figure 16.
var response = map[float64][]float64{
	-60: {3.9, 7.4, 10.7, 15.2, 19.6, 23.1, 23.2, 22.3, 21.2, 16.0},
	-50: {3.8, 7.4, 10.7, 15.2, 19.4, 21.4, 20.9, 19.9, 18.9, 15.1},
	-40: {3.7, 7.3, 10.6, 14.8, 16.8, 17.0, 16.2, 15.0, 14.5, 12.4},
	-30: {2.9, 5.8, 9.1, 12.1, 12.4, 12.0, 10.9, 9.2, 8.7, 7.5},
	-20: {-.7, 2.0, 5.8, 7.8, 7.4, 6.4, 5.4, 3.4, 2.8, 1.6},
	-10: {-4.0, -.7, 2.8, 3.4, 2.7, 2.3, 1.3, -1.0, -2.3, -3.7},
	0:   {-5.7, -2.0, -.2, .1, -.1, -.1, -.7, -3.5, -5.4, -7.2},
}

// beside is the boost in dB for a quiet sine wave at the same time as a loud one, from figure 19.
var beside = map[tapetest.Tone]map[float64]float64{
	{Frequency: 200, Level: -30}:   {50: 6.6, 95: 9.2, 800: 21.6, 2000: 23.5, 4000: 23.7},
	{Frequency: 200, Level: -10}:   {50: -.9, 95: 1.4, 800: 15.4, 2000: 20.8, 5000: 23.0},
	{Frequency: 200, Level: 0}:     {95: -1.7, 800: 10.8, 1600: 16.6, 4000: 21.6},
	{Frequency: 800, Level: -40}:   {200: 10.6, 1600: 19.5, 4000: 22.1},
	{Frequency: 800, Level: -20}:   {200: 6.5, 1250: 9.9, 4000: 17.2, 8000: 20.4, 14000: 16.6},
	{Frequency: 800, Level: 0}:     {50: -.9, 200: .7, 500: .3, 1000: .6},
	{Frequency: 3000, Level: -40}:  {200: 10.9, 1000: 16.7, 8000: 19.0, 14000: 16.4},
	{Frequency: 3000, Level: -20}:  {200: 7.0, 1000: 7.7, 8000: 11.2, 14000: 11.9},
	{Frequency: 3000, Level: 0}:    {200: 5.7, 1000: 1.7, 8000: .2, 14000: 2.4},
	{Frequency: 12000, Level: -50}: {1000: 22.4, 6300: 18.1, 14000: 16.1},
	{Frequency: 12000, Level: -30}: {200: 10.1, 1000: 15.6, 6300: 7.8, 14000: 8.1},
	{Frequency: 12000, Level: -10}: {200: 6.8, 1000: 6.7, 6300: -.3, 14000: -1.7},
}

// rates are the sample rates for the comparison with the figures.
var rates = []int{44100, 48000, 96000}

// TestEncoder compares the response of the encoder with figure 16.
func TestEncoder(t *testing.T) {
	var points []tapetest.Point
	for level, boosts := range response {
		for i, boost := range boosts {
			tolerance := 1.
			if frequencies[i] >= 10000 {
				tolerance = 2 // At these frequencies, the filters are not the same as the analog filters for all sample rates.
			}
			points = append(points, tapetest.Point{Frequency: frequencies[i], Level: level, Boost: boost, Tolerance: tolerance})
		}
	}
	tapetest.CheckEncoder(t, "dolbys", rates, points)
}

// TestModulationControl compares the response beside a loud sound with figure 19. At most frequencies, a loud sound must not
// decrease the noise reduction much.
func TestModulationControl(t *testing.T) {
	var points []tapetest.Point
	for tone, boosts := range beside {
		for frequency, boost := range boosts {
			// No harmonic of the loud sound has this frequency.
			points = append(points, tapetest.Point{Frequency: frequency + 7.5, Level: -75, Boost: boost, Tolerance: 2, Beside: tone})
		}
	}
	tapetest.CheckEncoder(t, "dolbys", rates[1:], points)
}

// TestOvershoot checks that the control follows a sudden sound at the reference level in less than 1 ms.
func TestOvershoot(t *testing.T) {
	const rate = 48000
	for _, frequency := range []float64{50, 200, 850, 3000, 10000} {
		stages := types.System(rate, 1)
		peak := 0.
		for i := range rate / 10 {
			v := compander.Reference * math.Sqrt2 * math.Sin(2*math.Pi*frequency*float64(i)/rate)
			for _, stage := range stages {
				v = stage.Encode(v)
			}
			if i > rate/1000 {
				peak = max(peak, math.Abs(v))
			}
		}
		if change := 20 * math.Log10(peak/compander.Reference/math.Sqrt2); change > 3 {
			t.Errorf("%g Hz: the peak is %.1f dB above the input", frequency, change)
		} else {
			t.Logf("%g Hz: %.1f dB", frequency, change)
		}
	}
}

// TestInverse checks that the decoder is the exact opposite of the encoder, also for very loud sounds.
func TestInverse(t *testing.T) { tapetest.CheckInverse(t, types.System) }

// TestDecoder checks the effect for the decoder.
func TestDecoder(t *testing.T) { tapetest.CheckDecoder(t, "dolbys", 1./16) }

// TestNoise checks the noise reduction.
func TestNoise(t *testing.T) { tapetest.CheckNoise(t, "dolbys", 14) }

// TestArguments checks the arguments and the size of the buffers.
func TestArguments(t *testing.T) { tapetest.CheckArguments(t, "dolbys") }

// BenchmarkEffect measures the encoder and the decoder.
func BenchmarkEffect(b *testing.B) { tapetest.Benchmark(b, "dolbys") }
