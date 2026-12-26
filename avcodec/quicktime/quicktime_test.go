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

package quicktime_test

import (
	_ "embed"
	"testing"

	_ "github.com/avsuite-go/ffmpeg/avcodec/quicktime"
	"github.com/avsuite-go/ffmpeg/internal/picturetest"
)

// archive has small files with the formats and the methods of the decoders.
const archive = "testdata/pictures.zip"

//go:embed testdata/pictures.txt
var list string

// TestPictures compares the decoders with the C version.
func TestPictures(t *testing.T) { picturetest.Check(t, archive, list) }

// FuzzPictures decodes damaged pictures.
func FuzzPictures(f *testing.F) { picturetest.Fuzz(f, archive) }

// BenchmarkPictures measures the speed of the decoders.
func BenchmarkPictures(b *testing.B) {
	picturetest.Benchmark(b, archive, "qtrle/rgb555.avi", "rpza/random.avi", "smc/random.avi", "8bps/24.avi")
}
