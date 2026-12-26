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

package siren

import (
	_ "embed"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, nil) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, nil) }

// TestFullRegion makes sure that a region without zeros is correct and has no noise.
func TestFullRegion(t *testing.T) {
	var region [regionSize]float32
	for i := range region {
		region[i] = 1
	}
	for _, number := range []int{noiseOnly - 2, noiseOnly - 1} {
		d := decoder{random: [4]uint32{1, 1, 1, 1}}
		noise, ok := d.noise(region[:], number, 1)
		if !ok || noise != 0 {
			t.Errorf("category %d: got the noise %g, %t", number, noise, ok)
		}
	}
}
