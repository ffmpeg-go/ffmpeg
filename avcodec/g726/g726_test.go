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

package g726_test

import (
	_ "embed"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avcodec/g726"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

var (
	//go:embed testdata/encoders.txt
	encoders string
	//go:embed testdata/decoders.txt
	decoders string
)

// correct makes no changes, because all bytes are permitted.
func correct(*avcodec.Parameters, []byte) {}

// TestEncoders compares the packets with the packets of the C version.
func TestEncoders(t *testing.T) { codectest.CheckEncodeList(t, encoders) }

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }

// BenchmarkEncoders measures the speed of each encoder.
func BenchmarkEncoders(b *testing.B) { codectest.BenchmarkEncoders(b, encoders) }
