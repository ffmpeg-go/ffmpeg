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

package noise_test

import (
	"os"
	"path/filepath"
	"testing"

	_ "github.com/avsuite-go/ffmpeg/sox/effect/noise"
	"github.com/avsuite-go/ffmpeg/sox/internal/soxtest"
)

// TestReference compares the effects with the C version.
func TestReference(t *testing.T) {
	soxtest.CompareReports(t, 2e-6, []soxtest.Case{
		{Effects: "noiseprof"},
		{Effects: "noiseprof -", Channels: 1, Frames: 2048},
		{Effects: "noiseprof", Channels: 3, Frames: 5000},
	})
	for channels, frames := range map[int]int{1: 44100, 2: 30000, 3: 2048, 4: 1500, 5: 100} {
		c := soxtest.Case{Effects: "noiseprof", Channels: channels, Frames: frames}
		name := filepath.Join(t.TempDir(), "profile.txt")
		if err := os.WriteFile(name, []byte(soxtest.Report(t, c, c.Input())), 0o600); err != nil {
			t.Fatal(err)
		}
		soxtest.Compare(t, []soxtest.Case{
			{Effects: "noisered " + name, Channels: channels, Frames: frames, Half: true},
			{Effects: "noisered " + name + " .1", Channels: channels, Frames: frames, Half: true},
		})
	}
}

// TestSpeech compares the effect speexdsp with the C version.
func TestSpeech(t *testing.T) {
	soxtest.Compare(t, []soxtest.Case{
		{Effects: "speexdsp", Frames: 441000},
		{Effects: "speexdsp -agc", Rate: 8000, Frames: 80000},
		{Effects: "speexdsp -AGC 20", Rate: 16000, Channels: 1, Frames: 80000},
		{Effects: "speexdsp -denoise", Rate: 48000, Half: true},
		{Effects: "speexdsp -denoise 40 -agc 0x10", Rate: 32000, Channels: 3},
		{Effects: "speexdsp -dereverb"},
		{Effects: "speexdsp -fps 100"},
		{Effects: "speexdsp -fps 7", Rate: 11025},
		{Effects: "speexdsp -spf 1", Frames: 3000},
		{Effects: "speexdsp -spf 2", Frames: 3000},
		{Effects: "speexdsp -spf 143", Frames: 100000}, // 2 x 11 x 13
		{Effects: "speexdsp -spf 625"},
		{Effects: "speexdsp -spf 1024", Rate: 96000},
		{Effects: "speexdsp -spf 100000"},
	})
}

// TestProfileFile checks that the profile in a file is the same as the profile in the report.
func TestProfileFile(t *testing.T) {
	c := soxtest.Case{Effects: "noiseprof", Frames: 3000}
	want := soxtest.Report(t, c, c.Input())
	name := filepath.Join(t.TempDir(), "profile.txt")
	c.Effects += " " + name
	soxtest.Run(t, c, c.Input())
	if got, err := os.ReadFile(name); err != nil || string(got) != want {
		t.Errorf("the file has %d bytes (%v), want %d", len(got), err, len(want))
	}
}

// TestProfileErrors checks profiles that are not correct.
func TestProfileErrors(t *testing.T) {
	for _, text := range []string{"", "Channel 0: 1, 2\n", "Channel 1: 1\n", "Channel 0: x\n", "text"} {
		name := filepath.Join(t.TempDir(), "profile.txt")
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		chain := soxtest.NewChain(t, soxtest.Case{Channels: 1}, 1000)
		if err := chain.Add("noisered", name); err == nil {
			t.Errorf("%q: want an error", text)
		}
	}
}
