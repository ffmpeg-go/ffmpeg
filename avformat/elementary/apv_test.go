// Tests of APV files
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
)

const headersAPV = "headers.apv" // The tiles in this file have only the first bytes of their data.

// TestAPV compares the packets and the properties of a file with those of FFmpeg, and writes the packets again.
func TestAPV(t *testing.T) {
	data := formattest.Load(t, headersAPV)
	formattest.CheckReference(t, "", headersAPV)
	checkWrite(t, "apv", "apv", data)
	formattest.Damage(t, "apv", data, nil)
}

// FuzzAPV reads APV files that the fuzzer makes.
func FuzzAPV(f *testing.F) {
	formattest.Fuzz(f, "apv", nil, formattest.Load(f, headersAPV))
}
