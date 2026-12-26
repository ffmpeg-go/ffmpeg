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

package mlp_test

import (
	"testing"

	_ "github.com/avsuite-go/ffmpeg/avcodec/mlp"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// recordings is the directory with the streams from scripts/make-recordings.sh.
const recordings = "testdata"

// TestDecoder compares the samples with the samples of the C version.
func TestDecoder(t *testing.T) { codectest.CheckRecordings(t, recordings) }

// FuzzDecoder gives changed packets to the decoder.
func FuzzDecoder(f *testing.F) { codectest.FuzzRecordings(f, recordings) }

// BenchmarkDecoder measures the speed of the decoder.
func BenchmarkDecoder(b *testing.B) { codectest.BenchmarkRecordings(b, recordings) }

// TestParser divides a stream into the packets of the encoder.
func TestParser(t *testing.T) { codectest.CheckParser(t, recordings) }
