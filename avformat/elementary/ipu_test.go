// Tests of the demuxer for IPU video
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

package elementary_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// TestIPUPictures reads a file with six pictures and compares the result with that of FFmpeg.
func TestIPUPictures(t *testing.T) {
	formattest.CheckReference(t, "", "random.ipu")
}

// FuzzIPU reads files that the fuzzer makes.
func FuzzIPU(f *testing.F) { formattest.Fuzz(f, "ipu", nil, formattest.Load(f, "random.ipu")) }
