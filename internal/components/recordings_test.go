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

package components_test

import (
	"os"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// TestRecordings compares the audio decoders with the C version. The variable AUDIO_RECORDINGS contains a directory with files
// from internal/codectest/testdata/record.c. Without it, the test does nothing, because the sample files are not in this repository.
func TestRecordings(t *testing.T) {
	directory := os.Getenv("AUDIO_RECORDINGS")
	if directory == "" {
		t.Skip("AUDIO_RECORDINGS is not set")
	}
	codectest.CheckRecordings(t, directory)
}

// BenchmarkRecordings measures the speed of the audio decoders with the same files.
func BenchmarkRecordings(b *testing.B) {
	directory := os.Getenv("AUDIO_RECORDINGS")
	if directory == "" {
		b.Skip("AUDIO_RECORDINGS is not set")
	}
	codectest.BenchmarkRecordings(b, directory)
}
