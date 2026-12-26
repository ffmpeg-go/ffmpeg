// Tests of the options of the H.264 decoder
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

package h264

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// TestSettings makes sure that the decoder accepts the flags of all codecs, and uses only its own flags.
//
// Parameters:
//   - t: the test.
func TestSettings(t *testing.T) {
	options := avutil.NewOptions(map[string]string{"flags": "+bitexact+output_corrupt"})
	got := readSettings(options)
	if err := options.Err(); err != nil {
		t.Fatal(err)
	}
	if !got.showDamaged || got.unaligned {
		t.Errorf("got showDamaged %t and unaligned %t", got.showDamaged, got.unaligned)
	}
}
