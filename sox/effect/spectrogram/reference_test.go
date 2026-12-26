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

package spectrogram_test

import (
	"image/png"
	"math"
	"os"
	"testing"

	"github.com/avsuite-go/ffmpeg/sox/effect"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/edit"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/spectrogram"
	"github.com/avsuite-go/ffmpeg/sox/internal/soxtest"
)

// TestPictures compares the pictures with the C version.
func TestPictures(t *testing.T) {
	soxtest.ComparePictures(t, 3, []soxtest.Case{
		{Effects: "spectrogram"},
		{Effects: "spectrogram", Channels: 1},
		{Effects: "spectrogram", Channels: 5, Frames: 30000},
		{Effects: "spectrogram", Channels: 1, Frames: 1},
		{Effects: "spectrogram -y 129", Channels: 1, Rate: 8000, Frames: 80000},
		{Effects: "spectrogram -x 300 -Y 200 -z 80 -Z -10 -q 20"},
		{Effects: "spectrogram -X 50 -d 3 -t Title -c Comment"},
		{Effects: "spectrogram -X 200 -x 100 -s"},
		{Effects: "spectrogram -S .25 -d .5 -n"},
		{Effects: "spectrogram -S 0:00.3 -n -Z 5 -a"},
		{Effects: "spectrogram -r"},
		{Effects: "spectrogram -r -m -y 65", Channels: 3},
		{Effects: "spectrogram -l -a"},
		{Effects: "spectrogram -l -m -g -X 1 -y 64", Channels: 1, Rate: 1000, Frames: 4000000},
		{Effects: "spectrogram -g", Channels: 1, Rate: 1000, Frames: 100000},
		{Effects: "spectrogram -h"},
		{Effects: "spectrogram -h -l -p 4"},
		{Effects: "spectrogram -h -m -p 2"},
		{Effects: "spectrogram -h -m -p 5"},
		{Effects: "spectrogram -A"},
		{Effects: "spectrogram -p 2 -q 0"},
		{Effects: "spectrogram -p 3"},
		{Effects: "spectrogram -p 6"},
		{Effects: "spectrogram -L"},
		{Effects: "spectrogram -L -R 20:20k", Channels: 1},
		{Effects: "spectrogram -L -y 64 -R 300:3k", Channels: 3},
		{Effects: "spectrogram -i -R 1k:9k"},
		{Effects: "spectrogram -i -f 50 -R 0:20k", Channels: 1},
		{Effects: "spectrogram -i -R 100:200", Channels: 1},
		{Effects: "spectrogram -i -n -R 0:21.9k"},
		{Effects: "spectrogram -R 100:200", Channels: 1},
		{Effects: "spectrogram -f 100", Channels: 1},
		{Effects: "spectrogram -w Hamming"},
		{Effects: "spectrogram -w bart"},
		{Effects: "spectrogram -w rect -s"},
		{Effects: "spectrogram -w Kaiser -W 3"},
		{Effects: "spectrogram -w Dolph -W -2"},
		{Effects: "spectrogram -w Dolph -y 100", Channels: 1},
	})
}

// TestInterpolation checks the option -i on a logarithmic axis, which stops the C version. The picture must have the same
// tone as a picture without this option.
func TestInterpolation(t *testing.T) {
	const rate, frequency = 8000, 1000
	in := make([]int32, rate)
	for i := range in {
		in[i] = int32(math.Sin(2*math.Pi*frequency*float64(i)/rate) * 1e9)
	}
	brightest := func(options string) int {
		path := t.TempDir() + "/a.png"
		soxtest.Run(t, soxtest.Case{Effects: "spectrogram -L -R 100:4k -r -m " + options + " -o " + path, Rate: rate, Channels: 1}, in)
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		picture, err := png.Decode(file)
		if err != nil {
			t.Fatal(err)
		}
		row, best := 0, uint32(0)
		for y := range picture.Bounds().Dy() {
			if level, _, _, _ := picture.At(400, y).RGBA(); level > best {
				row, best = y, level
			}
		}
		return row
	}
	if got, want := brightest("-i"), brightest(""); got < want-4 || got > want+4 {
		t.Errorf("the tone is in row %d, want %d", got, want)
	}
}

// TestReference checks that the effect does not change the sound. With the option -T, the sound ends with the picture.
func TestReference(t *testing.T) {
	soxtest.Compare(t, []soxtest.Case{{Effects: "spectrogram -o " + t.TempDir() + "/a.png"}})
	in := soxtest.Case{Frames: 100000}.Input()
	out, _ := soxtest.Run(t, soxtest.Case{Effects: "spectrogram -T -x 100 -X 100 -o " + t.TempDir() + "/b.png"}, in)
	if len(out) < 44100*2 || len(out) >= len(in) {
		t.Errorf("got %d samples, want a little more than one second", len(out))
	}
}

// TestUnknownLength checks a sound without a known length.
func TestUnknownLength(t *testing.T) {
	c := soxtest.Case{Effects: "spectrogram -o " + t.TempDir() + "/a.png"}
	in := c.Input()
	b := &soxtest.Buffer{In: in}
	if err := soxtest.NewChain(t, c, effect.UnknownLength).Run(b, b); err != nil || len(b.Out) != len(in) {
		t.Errorf("got %d samples and the error %v, want %d samples", len(b.Out), err, len(in))
	}
}
