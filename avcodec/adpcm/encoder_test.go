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

package adpcm_test

import (
	_ "embed"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/encoders.txt
var encoders string

// TestEncoders compares the packets with the packets of the C version.
func TestEncoders(t *testing.T) { codectest.CheckEncodeList(t, encoders) }

// BenchmarkEncoders measures the speed of each encoder.
func BenchmarkEncoders(b *testing.B) { codectest.BenchmarkEncoders(b, encoders) }
