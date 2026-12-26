// Tests for the filters that read data from the lines of an analog video signal
//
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

package picture

import (
	"math"
	"math/rand/v2"
	"testing"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// captionLine draws a line of an NTSC signal with 720 pixels.
//
// Parameters:
//   - code: the two bytes of the caption.
//   - noise: the largest change of a pixel.
func captionLine(code [2]byte, noise int) []uint8 {
	const black, white, start = 16, 200, 15
	period := 26.8 // The size of a bit.
	line := make([]float64, 720)
	for i := range line {
		line[i] = black
	}
	// The line starts with seven periods of a sine wave.
	for i := range int(7 * period) {
		line[start+i] += (white - black) * (1 - math.Cos(2*math.Pi*float64(i)/period)) / 2
	}
	bits := uint(code[1])<<11 | uint(code[0])<<3 | 1<<2
	for i := range int(captionBits * period) {
		if bits>>int(float64(i)/period)&1 != 0 {
			line[start+int(7*period+float64(i))] = white
		}
	}
	random := rand.New(rand.NewPCG(1, 2))
	pixels := make([]uint8, len(line))
	for i, v := range line {
		pixels[i] = uint8(v) + uint8(random.IntN(2*noise+1)-noise)
	}
	return pixels
}

// timecodeLine draws a line with a timecode.
//
// Parameters:
//   - data: the groups, without the checksum.
func timecodeLine(data [9]byte) []uint8 {
	data[8] = timecodeChecksum(data)
	line := make([]uint8, 768)
	for i := range 90 {
		bit := byte(i%10&1 ^ 1) // The group starts with a white bit and a black bit.
		if i%10 >= 2 {
			bit = data[i/10] >> (i%10 - 2) & 1
		}
		for x := range 8 {
			line[24+8*i+x] = 16 + 200*bit
		}
	}
	return line
}

// newLineFilter makes a filter that gets a gray picture with one line.
//
// Parameters:
//   - name: the name of the filter.
//   - options: the options.
//   - width: the size of the line.
func newLineFilter(tb testing.TB, name string, options map[string]string, width int) avfilter.Filter {
	tb.Helper()
	d, err := avfilter.ByName(name)
	if err != nil {
		tb.Fatal(err)
	}
	f, err := d.New(&avfilter.Context{Type: d}, avutil.NewOptions(options))
	if err != nil {
		tb.Fatal(err)
	}
	if c, ok := f.(avfilter.InputConfigurer); ok {
		in := &avfilter.Link{}
		in.Width, in.Height, in.PixelFormat = width, 1, pixelFormat(tb, "gray")
		if err := c.ConfigureInput(in); err != nil {
			tb.Fatal(err)
		}
	}
	return f
}

// pixelFormat returns the pixel format with a name.
//
// Parameters:
//   - name: the name.
func pixelFormat(tb testing.TB, name string) avutil.PixelFormat {
	tb.Helper()
	formats := avfilter.PixelFormatsByName(name)
	if len(formats) != 1 {
		tb.Fatalf("no pixel format %s", name)
	}
	return formats[0]
}

// TestCaptionLine reads captions from lines with noise.
func TestCaptionLine(t *testing.T) {
	r := newLineFilter(t, "readeia608", map[string]string{"scan_max": "0"}, 720).(*captionReader)
	for _, noise := range []int{0, 5, 15} {
		for _, want := range [][2]byte{{0x94, 0x20}, {0x80, 0x80}, {0xC8, 0xE5}, {0xFF, 0x01}} {
			readLine(r.input, captionLine(want, noise), true)
			if got, ok := r.findCode(); !ok || got != want {
				t.Errorf("noise %d: got %x and %t, want %x", noise, got, ok, want)
			}
		}
	}
	r.checksParity = true
	readLine(r.input, captionLine([2]byte{0x14, 0x20}, 0), false)
	if got, ok := r.findCode(); !ok || got != [2]byte{0x7F, 0x20} {
		t.Errorf("a parity error gives %x and %t", got, ok)
	}
	clear(r.input)
	if got, ok := r.findCode(); ok {
		t.Errorf("a black line gives the code %x", got)
	}
}

// TestTimecodeLine reads a timecode.
func TestTimecodeLine(t *testing.T) {
	r := newLineFilter(t, "readvitc", nil, 0).(*timecodeReader)
	line := timecodeLine([9]byte{0x09, 0x06, 0x08, 0x05, 0x04, 0x03, 0x02, 0x01})
	data, ok := r.readGroups(line)
	if got := timecodeText(data); !ok || got != "12:34:58;29" {
		t.Errorf("got %s and %t", got, ok)
	}
	line[24+8*3] ^= 0xFF // This pixel is not in the center of a bit.
	if _, ok := r.readGroups(line); !ok {
		t.Error("an error at the edge of a bit has an effect")
	}
	for x := range 8 {
		line[24+8*12+x] = 216
	}
	if _, ok := r.readGroups(line); ok {
		t.Error("the filter accepts an incorrect checksum")
	}
	if _, ok := r.readGroups(line[:100]); ok {
		t.Error("the filter accepts a short line")
	}
}

// BenchmarkCaptionLine measures the search for captions in one line.
func BenchmarkCaptionLine(b *testing.B) {
	r := newLineFilter(b, "readeia608", map[string]string{"scan_max": "0"}, 720).(*captionReader)
	line := captionLine([2]byte{0x94, 0x20}, 5)
	b.SetBytes(int64(len(line)))
	for b.Loop() {
		readLine(r.input, line, true)
		r.findCode()
	}
}
