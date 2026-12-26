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

package avfilter_test

import (
	"bytes"
	"crypto/md5"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/adler32"
	"github.com/avsuite-go/ffmpeg/internal/filtertest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// runFATE runs a graph and returns the bytes of its frames.
//
// Parameters:
//   - text: the description of the graph.
//   - flags: the flags of the scale filters that the graph adds.
//   - limit: the number of frames.
//   - input: the picture for the input of the graph, or nil if the graph has no input. It has the size of the FATE video.
//   - f: the pixel format of the input.
func runFATE(t *testing.T, text, flags string, limit int, input []byte, f avutil.PixelFormat) []byte {
	t.Helper()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	g := &avfilter.Graph{ScaleOptions: map[string]string{"flags": flags}}
	defer g.Close()
	inputs, outputs, err := g.Parse(text)
	check(err)
	var source *avfilter.Source
	if input != nil {
		source, err = g.AddSource("in", avfilter.Properties{
			Type: avutil.MediaVideo, TimeBase: avutil.Rational{Num: 1, Den: 25}, PixelFormat: f,
			Width: testmedia.VideoWidth, Height: testmedia.VideoHeight,
		})
		check(err)
		check(avfilter.Connect(source.Context(), 0, inputs[0].Filter, inputs[0].Index))
	}
	sink, err := g.AddSink("out", avutil.MediaVideo, avfilter.Formats{})
	check(err)
	check(avfilter.Connect(outputs[0].Filter, outputs[0].Index, sink.Context(), 0))
	check(g.Configure())
	if source != nil {
		frame := &avutil.Frame{PixelFormat: f, Width: testmedia.VideoWidth, Height: testmedia.VideoHeight}
		check(frame.SetImage(input))
		check(source.Write(frame))
		source.Finish(1)
	}
	var out []byte
	for range limit {
		frame, err := sink.Read()
		if err == io.EOF {
			break
		}
		check(err)
		out = append(out, filtertest.FrameBytes(t, frame)...)
		frame.Release()
	}
	return out
}

// TestFATEPixelFormats has the FATE tests of the group pixfmt. Each of them converts a picture to a pixel format and back.
func TestFATEPixelFormats(t *testing.T) {
	list, err := os.ReadFile("testdata/pixfmt.txt")
	if err != nil {
		t.Fatal(err)
	}
	const exact = "+accurate_rnd+bitexact"
	video := testmedia.Video(1)
	for line := range strings.Lines(string(list)) {
		fields := strings.Fields(line) // The name, the checksum and the size.
		t.Run(fields[0], func(t *testing.T) {
			t.Parallel()
			from, to, synthetic := strings.Cut(fields[0], "-")
			var out []byte
			if !synthetic {
				format, err := avutil.ParsePixelFormat(from)
				if err != nil {
					t.Fatal(err)
				}
				middle := runFATE(t, "scale=352:288,format="+from, exact, 1, video, avutil.PixelFormatYUV420P)
				out = runFATE(t, "scale=352:288,format=yuv444p:color_ranges=tv", exact, 1, middle, format)
			} else {
				source := "yuvtestsrc"
				if from[:2] == "gb" || from[:2] == "rg" {
					source = "rgbtestsrc"
				}
				// All pictures are equal, so only one conversion is necessary.
				out = bytes.Repeat(runFATE(t, source+"=s=352x288,format="+from+",scale=flags="+exact+":sws_dither=none,format="+to+
					",scale=352:288,format="+from+":color_ranges=tv", exact, 1, nil, 0), 25)
			}
			if got := fmt.Sprintf("%x %d", md5.Sum(out), len(out)); got != fields[1]+" "+fields[2] {
				t.Errorf("got %s, want %s", got, fields[1:])
			}
		})
	}
}

// TestFATEScale has the FATE tests of the group libswscale that use the command-line tool.
func TestFATEScale(t *testing.T) {
	video := testmedia.Video(1)
	const colors = "scale=in_color_matrix=%s:in_range=limited:out_color_matrix=bt601:out_range=full:flags=+accurate_rnd+bitexact"
	const mono = "color=%s:r=1,scale=%sflags=bilinear+bitexact:sws_dither=ed,format=%s"
	const odd = "testsrc2=s=40x8:r=1,format=%s,crop=39:8:0:0:exact=1,scale,format=%s"
	for _, test := range []struct {
		name, text string
		input      []byte
		want       uint32
	}{
		{"yuv-colorspace", fmt.Sprintf(colors, "bt709"), video, 0xa0ea32ac},
		{"yuv-range", fmt.Sprintf(colors, "bt601"), video, 0xbc7a0fa2},
		{"monob-ed-tail", fmt.Sprintf(mono, "white:s=100x8", "", "monob"), nil, 0x2a1b6720},
		{"monow-ed-tail", fmt.Sprintf(mono, "black:s=100x8", "", "monow"), nil, 0x2a1b6720},
		{"monob-ed-tail-bilinear", fmt.Sprintf(mono, "white:s=102x8", "102:16:", "monob"), nil, 0x858ccf00},
		{"monow-ed-tail-bilinear", fmt.Sprintf(mono, "black:s=102x8", "102:16:", "monow"), nil, 0x858ccf00},
		{"yuv2rgb-odd-yuv420p-bgr48le", fmt.Sprintf(odd, "yuv420p", "bgr48le"), nil, 0xff4fd0e1},
		{"yuv2rgb-odd-yuv420p-rgb4", fmt.Sprintf(odd, "yuv420p", "rgb4"), nil, 0x2ada3326},
		{"yuv2rgb-odd-yuv422p-rgb4", fmt.Sprintf(odd, "yuv422p", "rgb4"), nil, 0x2b8232c0},
		{"yuv2rgb-odd-yuv422p-rgb48le", fmt.Sprintf(odd, "yuv422p", "rgb48le"), nil, 0x5ffecf3d},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := adler32.Update(0, runFATE(t, test.text, "bicubic", 1, test.input, avutil.PixelFormatYUV420P)); got != test.want {
				t.Errorf("got %#x, want %#x", got, test.want)
			}
		})
	}
}
