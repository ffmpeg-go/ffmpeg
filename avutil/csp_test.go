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

package avutil

import "testing"

// TestGamutPrimaries finds the color primaries again from their coordinates.
func TestGamutPrimaries(t *testing.T) {
	for p := PrimariesBT709; p <= PrimariesEBU3213; p++ {
		g, ok := p.Gamut()
		if !ok {
			continue
		}
		// Some sets of primaries have the same coordinates. The function returns the first one.
		if same, _ := g.Primaries().Gamut(); same != g {
			t.Errorf("the coordinates of %v give %v", p, g.Primaries())
		}
		g.Red.X.Num += g.Red.X.Den / 100
		if got := g.Primaries(); got != PrimariesUnspecified {
			t.Errorf("incorrect coordinates of %v give %v", p, got)
		}
	}
}
