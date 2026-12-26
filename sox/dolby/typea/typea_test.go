// Tests for the effect dolbya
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

package typea_test

import (
	"math"
	"testing"

	"github.com/avsuite-go/ffmpeg/sox/dolby/internal/compander"
	"github.com/avsuite-go/ffmpeg/sox/dolby/internal/tapetest"
	"github.com/avsuite-go/ffmpeg/sox/dolby/typea"
)

// TestEncoder compares the encoder with the manual of the Dolby 361.
func TestEncoder(t *testing.T) {
	// "Providing 10 dB of noise reduction from 30 Hz to 5 kHz, rising to 15 dB at 15 kHz", page 3.3.
	points := tapetest.Curve(-50, 1, map[float64]float64{30: 10, 80: 10, 300: 10, 1000: 10, 3000: 10, 15000: 15})
	// The test of the module in the record mode, page 12.6.
	points = append(points, tapetest.Point{Frequency: 850, Level: -40, Boost: 10, Tolerance: .5})
	// "At the Dolby Tone level and frequency (850 Hz) this action is -1/2 dB during recording". At this level, the response "varies
	// from flat by about 1/2 dB", page 8.19. The design did not use these two values.
	points = append(points, tapetest.Point{Frequency: 850, Level: 0, Boost: -.5, Tolerance: .3})
	points = append(points, tapetest.Curve(0, .7, map[float64]float64{50: 0, 300: 0, 3000: 0, 6000: 0, 15000: 0})...)
	tapetest.CheckEncoder(t, "dolbya", []int{44100, 48000, 96000, 192000}, points)
}

// TestService compares the effect with the values that a technician must measure in a Dolby 363 for the type A, from page 7-2 of
// its manual. The design did not use these values. At lower sample rates, the digital filters have an error at 8 kHz.
func TestService(t *testing.T) {
	const level = -24
	for rate, tolerance := range map[int]float64{44100: .8, 48000: .8, 96000: .3} {
		encoder := tapetest.Curve(level, tolerance, map[float64]float64{80: 5.2, 800: 5, 8000: 6.9})
		decoder := tapetest.Curve(level, tolerance, map[float64]float64{80: -8.6, 800: -8.9, 8000: -11.3})
		t.Run("encoder", func(t *testing.T) { tapetest.CheckEncoder(t, "dolbya", []int{rate}, encoder) })
		t.Run("decoder", func(t *testing.T) { tapetest.CheckResponse(t, "dolbya", []int{rate}, decoder) })
	}
}

// TestOvershoot checks that a sudden sound at full scale does not become more than 2 dB louder. This is the limit for "extreme
// transient conditions", page 10.12. The manual does not give their level.
func TestOvershoot(t *testing.T) {
	const rate = 48000
	for _, frequency := range []float64{50, 850, 6000, 15000} {
		stage := typea.System(rate, 1)[0]
		peak := 0.
		for i := range rate / 10 {
			peak = max(peak, math.Abs(stage.Encode(compander.FullScale*math.Sin(2*math.Pi*frequency*float64(i)/rate))))
		}
		if change := 20 * math.Log10(peak/compander.FullScale); change > 2 {
			t.Errorf("%g Hz: the peak is %.1f dB above the input", frequency, change)
		} else {
			t.Logf("%g Hz: %.1f dB", frequency, change)
		}
	}
}

// TestDecoder checks that the decoder is the opposite of the encoder.
func TestDecoder(t *testing.T) { tapetest.CheckDecoder(t, "dolbya", 1) }

// TestNoise checks the noise reduction.
func TestNoise(t *testing.T) { tapetest.CheckNoise(t, "dolbya", 10) }

// TestArguments checks the arguments and the size of the buffers.
func TestArguments(t *testing.T) { tapetest.CheckArguments(t, "dolbya") }

// BenchmarkEffect measures the encoder and the decoder.
func BenchmarkEffect(b *testing.B) { tapetest.Benchmark(b, "dolbya") }
