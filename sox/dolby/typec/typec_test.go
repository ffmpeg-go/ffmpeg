// Tests for the effect dolbyc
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

package typec_test

import (
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/sox/dolby/internal/tapetest"
	_ "github.com/avsuite-go/ffmpeg/sox/dolby/typec"
)

// dataSheets has the values of two integrated circuits for Dolby C.
func dataSheets() []tapetest.Point {
	points := slices.Concat(
		// Hitachi HA12141, "Electrical Characteristics". The tolerances are those of the data sheet.
		tapetest.Curve(-20, 2, map[float64]float64{1000: 5.9}),
		tapetest.Curve(-30, 2, map[float64]float64{700: 11.8}),
		tapetest.Curve(-60, 1.5, map[float64]float64{1000: 19.6}),
		// Philips TEA0665, "Characteristics", with the level of the input removed.
		tapetest.Curve(0, 1.5, map[float64]float64{5000: -2.3}),
		tapetest.Curve(-20, 2, map[float64]float64{1000: 5.9, 5000: 2.9}),
		tapetest.Curve(-30, 1.5, map[float64]float64{1000: 11.4}),
		tapetest.Curve(-40, 1.5, map[float64]float64{200: 8.1, 5000: 13.5}),
	)
	// Hitachi HA12141, figure "Encode Boost vs. Frequency (NR-C)". The values come from the curves, with an accuracy of 0.2 dB.
	// The tolerance is the usual one of the data sheet.
	frequencies := []float64{100, 200, 300, 700, 2000, 5000, 10000, 14500}
	for level, boosts := range map[float64][]float64{
		0:   {0, 0, 0, -.1, -1, -2.5, -4, -6.5},
		-20: {2.7, 5.3, 6.2, 6.5, 4.8, 2.9, 2.3, 1.5},
		-30: {2.9, 7.5, 10.5, 12, 10.5, 8.6, 8.3, 7.6},
		-40: {3, 8, 12, 16.7, 15, 14, 14, 12.6},
		-60: {3, 8.1, 12.4, 18.7, 21.3, 21.2, 19.5, 15.6},
	} {
		for i, boost := range boosts {
			points = append(points, tapetest.Point{Frequency: frequencies[i], Level: level, Boost: boost, Tolerance: 2})
		}
	}
	return points
}

// TestEncoder compares the encoder with the data sheets.
func TestEncoder(t *testing.T) {
	tapetest.CheckEncoder(t, "dolbyc", []int{44100, 48000, 96000, 192000}, dataSheets())
}

// TestDecoder checks that the decoder is the opposite of the encoder.
func TestDecoder(t *testing.T) { tapetest.CheckDecoder(t, "dolbyc", 1) }

// TestNoise checks the noise reduction.
func TestNoise(t *testing.T) { tapetest.CheckNoise(t, "dolbyc", 12) }

// TestArguments checks the arguments and the size of the buffers.
func TestArguments(t *testing.T) { tapetest.CheckArguments(t, "dolbyc") }

// BenchmarkEffect measures the encoder and the decoder.
func BenchmarkEffect(b *testing.B) { tapetest.Benchmark(b, "dolbyc") }
