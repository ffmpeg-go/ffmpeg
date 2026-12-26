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

package aiff_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// files lists the files in testdata. FFmpeg made them.
var files = []string{"plain.aiff", "compressed.aifc", "cover.aiff"}

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) {
	formattest.CheckFiles(t, "", files...)
}

// TestWrite writes the same files as FFmpeg.
func TestWrite(t *testing.T) {
	formattest.CheckCopy(t, "aiff", nil, "plain.aiff", "compressed.aifc")
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	formattest.Fuzz(f, "aiff", nil, formattest.Load(f, files[0]))
}

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "aiff", formattest.Load(b, "plain.aiff"))
}

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) {
	in, packets := formattest.Read(b, "aiff", formattest.Load(b, "plain.aiff"), nil)
	formattest.BenchmarkWrite(b, "aiff", formattest.Copy(in, packets, nil))
}
