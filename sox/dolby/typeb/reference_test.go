// Comparison of the effect dolbyb with SoX
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License version 2
// as published by the Free Software Foundation.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

package typeb_test

import (
	"testing"

	_ "github.com/avsuite-go/ffmpeg/sox/dolby/typeb"
	"github.com/avsuite-go/ffmpeg/sox/internal/soxtest"
)

// TestReference compares the effect with the C version.
func TestReference(t *testing.T) {
	// The C version keeps the results of the calibration in this directory. If it finds a result there, it does not use the
	// new gain for the side path. It cannot write to this directory, thus it always does the calibration.
	t.Setenv("HOME", t.TempDir()+"/missing")
	soxtest.Compare(t, []soxtest.Case{
		{Effects: "dolbyb -e", Frames: 20000},
		{Effects: "dolbyb", Frames: 20000},
		{Effects: "dolbyb -e -f 1", Channels: 1, Frames: 20000},
		{Effects: "dolbyb -e -f 2", Channels: 1, Frames: 20000},
		{Effects: "dolbyb -e -f 3", Channels: 1, Frames: 20000},
		{Effects: "dolbyb -f 1", Channels: 1, Frames: 20000},
		{Effects: "dolbyb -f 2", Channels: 1, Frames: 20000},
		{Effects: "dolbyb -f 3", Channels: 1, Frames: 20000},
		{Effects: "dolbyb -e -h", Channels: 1, Rate: 48000, Frames: 20000},
		{Effects: "dolbyb -h -u 3 -t 10", Channels: 1, Frames: 20000},
		{Effects: "dolbyb -u 1 -a 0 -t -20", Channels: 1, Rate: 22050, Frames: 20000},
		{Effects: "dolbyb -a -100", Channels: 1, Rate: 96000, Frames: 20000},
	})
}

// TestErrors checks arguments that are not correct.
func TestErrors(t *testing.T) {
	for _, args := range [][]string{{"x"}, {"-u", "101"}, {"-t", "x"}, {"-a", "1"}, {"-f", "5"}, {"-k"}} {
		if err := soxtest.NewChain(t, soxtest.Case{}, 88200).Add("dolbyb", args...); err == nil {
			t.Errorf("%q: want an error", args)
		}
	}
}

// TestBufferSize checks that the output does not depend on the size of the buffers, also for very short sounds.
func TestBufferSize(t *testing.T) {
	for _, text := range []string{"dolbyb -e", "dolbyb"} {
		for _, frames := range []int{1, 2, 3000} {
			soxtest.CheckBufferSizes(t, soxtest.Case{Effects: text, Frames: frames})
		}
		soxtest.Run(t, soxtest.Case{Effects: text}, nil) // A sound without samples must not cause a failure.
	}
}

// BenchmarkEffect measures the encoder and the decoder.
func BenchmarkEffect(b *testing.B) { soxtest.Benchmark(b, []string{"dolbyb -e", "dolbyb"}) }
