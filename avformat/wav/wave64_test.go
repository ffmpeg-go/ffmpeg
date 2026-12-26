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

package wav_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// TestReadWave64 compares the packets and the streams of Wave64 files with those of FFmpeg, and reads files with errors.
func TestReadWave64(t *testing.T) {
	formattest.CheckFiles(t, "", "plain.w64", "adpcm.w64")
}

// TestWriteWave64 writes the same file as FFmpeg.
func TestWriteWave64(t *testing.T) {
	formattest.CheckCopy(t, "w64", nil, "plain.w64")
}

// FuzzWave64 reads files that the fuzzer makes.
func FuzzWave64(f *testing.F) {
	formattest.Fuzz(f, "w64", nil, formattest.Load(f, "plain.w64"))
}
