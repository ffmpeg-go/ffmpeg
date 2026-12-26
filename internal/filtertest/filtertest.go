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

// Package filtertest compares filter graphs with the C version of FFmpeg.
package filtertest

import (
	"fmt"
	"io"
	"math"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/adler32"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// FrameBytes returns the samples of a frame as the encoders for raw data write them.
//
// Parameters:
//   - f: the frame.
func FrameBytes(t *testing.T, f *avutil.Frame) []byte {
	if f.Type() == avutil.MediaVideo {
		size, err := avutil.ImageSize(f.PixelFormat, f.Width, f.Height)
		if err != nil {
			t.Fatal(err)
		}
		image := make([]byte, size)
		if err := f.CopyImage(image); err != nil {
			t.Fatal(err)
		}
		return image
	}
	size := f.SampleFormat.Size()
	if !f.SampleFormat.Planar() {
		return f.Data[0][:f.Samples*f.Layout.Channels*size]
	}
	var out []byte
	for i := range f.Samples {
		for _, plane := range f.Data {
			out = append(out, plane[i*size:][:size]...)
		}
	}
	return out
}

// NewGraph makes a graph from a description that has one output, and a sink for this output.
//
// Parameters:
//   - text: the description.
//   - formats: the formats that the sink permits.
func NewGraph(text string, formats avfilter.Formats) (*avfilter.Graph, *avfilter.Sink, error) {
	return newGraph(&avfilter.Graph{}, text, formats)
}

// newGraph is [NewGraph] for a graph that already has its settings.
//
// Parameters:
//   - g: the empty graph.
//   - text, formats: refer to NewGraph.
func newGraph(g *avfilter.Graph, text string, formats avfilter.Formats) (*avfilter.Graph, *avfilter.Sink, error) {
	_, outputs, err := g.Parse(text)
	if err != nil {
		return g, nil, err
	}
	if len(outputs) != 1 {
		return g, nil, fmt.Errorf("the graph has %d outputs, want 1", len(outputs))
	}
	sink, err := g.AddSink("out", outputs[0].Type(false), formats)
	if err != nil {
		return g, nil, err
	}
	if err := avfilter.Connect(outputs[0].Filter, outputs[0].Index, sink.Context(), 0); err != nil {
		return g, nil, err
	}
	return g, sink, g.Configure()
}

// Run describes each frame of a graph with the same text as the muxer framecrc.
//
// Parameters:
//   - text: the description of the graph.
//   - formats: the formats that the encoder supports.
func Run(t *testing.T, text string, formats avfilter.Formats) string {
	t.Helper()
	g, sink, err := NewGraph(text, formats)
	defer g.Close()
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for {
		frame, err := sink.Read()
		if err == io.EOF {
			return out.String()
		}
		if err != nil {
			t.Fatal(err)
		}
		if rate := sink.Properties().FrameRate; frame.Duration == 0 && rate.Num > 0 && rate.Den > 0 {
			frame.Duration = avutil.RescaleTime(1, rate.Inverse(), sink.Properties().TimeBase) // As in the command.
		}
		data := FrameBytes(t, frame)
		fmt.Fprintf(&out, "%d %d %d %#08x\n", frame.PTS, frame.Duration, len(data), adler32.Update(0, data))
		frame.Release()
	}
}

// Reference is [Run] with the C version of FFmpeg.
//
// Parameters:
//   - text: the description of the graph.
//   - args: more arguments for the output.
func Reference(t *testing.T, text string, args ...string) string {
	t.Helper()
	// With several threads, the filter overlay of FFmpeg can read alpha that a different thread already changed.
	command := append([]string{"-filter_complex_threads", "1", "-filter_complex", text + "[out]", "-map", "[out]", "-fps_mode", "passthrough",
		"-enc_time_base", "filter", "-c:v", "rawvideo"}, args...)
	var out strings.Builder
	for line := range strings.Lines(string(reftest.FFmpeg(t, append(command, "-f", "framecrc", "-")...))) {
		if line[0] != '#' {
			f := strings.FieldsFunc(line, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' })
			fmt.Fprintf(&out, "%s %s %s %s\n", f[2], f[3], f[4], f[5])
		}
	}
	return out.String()
}

// Compare runs a graph with the two versions and compares all frames.
//
// Parameters:
//   - text: the description of the graph.
//   - formats: the formats that the encoder supports.
//   - args: more arguments for the output of FFmpeg.
func Compare(t *testing.T, text string, formats avfilter.Formats, args ...string) {
	t.Run(text, func(t *testing.T) {
		t.Parallel()
		want := Reference(t, text, args...)
		if want == "" {
			t.Fatal("FFmpeg made no frames")
		}
		got := Run(t, text, formats)
		if got == want {
			return
		}
		a, b := strings.Split(got, "\n"), strings.Split(want, "\n")
		for i := range min(len(a), len(b)) {
			if a[i] != b[i] {
				t.Fatalf("frame %d of %d: got %q, want %q of %d", i, len(a)-1, a[i], b[i], len(b)-1)
			}
		}
		t.Fatalf("got %d frames, want %d", len(a)-1, len(b)-1)
	})
}

// exactLibrary tells if the C library of the machine gives the same angles and roots as the port. On ARM, the library uses fused
// operations for functions such as atan2f, hypotf and cbrtf. Thus their last bits are different.
var exactLibrary = runtime.GOARCH != "arm64"

// CompareNearly is [Compare] for a picture that depends on the last bits of an angle or a root. If the C library is different, it
// permits some different bytes in each frame.
//
// Parameters:
//   - text, formats, args: refer to Compare.
//   - share: the largest part of the bytes of a frame that can be different.
func CompareNearly(t *testing.T, text string, formats avfilter.Formats, share float64, args ...string) {
	if exactLibrary {
		Compare(t, text, formats, args...)
		return
	}
	t.Run(text, func(t *testing.T) {
		t.Parallel()
		command := append([]string{"-filter_complex_threads", "1", "-filter_complex", text + "[out]", "-map", "[out]", "-fps_mode", "passthrough",
			"-c:v", "rawvideo"}, args...)
		want := reftest.FFmpeg(t, append(command, "-f", "rawvideo", "-")...)
		g, sink, err := NewGraph(text, formats)
		defer g.Close()
		if err != nil {
			t.Fatal(err)
		}
		for number := 0; ; number++ {
			frame, err := sink.Read()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			got := FrameBytes(t, frame)
			frame.Release()
			if len(got) > len(want) {
				t.Fatalf("frame %d: FFmpeg has only %d bytes", number, len(want))
			}
			different := 0
			for i, v := range got {
				if v != want[i] {
					different++
				}
			}
			if limit := int(share * float64(len(got))); different > limit {
				t.Errorf("frame %d: %d of %d bytes are different, and the limit is %d", number, different, len(got), limit)
			}
			want = want[len(got):]
		}
		if len(want) != 0 {
			t.Errorf("FFmpeg has %d more bytes", len(want))
		}
	})
}

// address is the start of a message from a filter in the output of FFmpeg.
var address = regexp.MustCompile(`(?m)^\[(Parsed_\w+) @ \w+\] `)

// CompareMessages runs a graph with the two versions and compares the messages of the filters.
//
// Parameters:
//   - text: the description of the graph.
//   - ignored: the messages that the function does not compare, or nil. Each match must end with the end of a line.
//   - args: more global arguments for FFmpeg.
func CompareMessages(t *testing.T, text string, ignored *regexp.Regexp, args ...string) {
	compareMessages(t, text, ignored, 0, args)
}

// CompareMessagesNearly is [CompareMessages] for numbers that depend on the last bits of an angle or a root. If the C library is
// different, it permits small differences.
//
// Parameters:
//   - text, ignored, args: refer to CompareMessages.
//   - tolerance: the largest difference of a number.
func CompareMessagesNearly(t *testing.T, text string, ignored *regexp.Regexp, tolerance float64, args ...string) {
	if exactLibrary {
		tolerance = 0
	}
	compareMessages(t, text, ignored, tolerance, args)
}

// number is a decimal number in a message.
var number = regexp.MustCompile(`-?\d+(\.\d+)?`)

// cutMessage removes a message from a text.
//
// Parameters:
//   - text: the text.
//   - message: one line.
//   - tolerance: the largest difference of a number.
func cutMessage(text, message string, tolerance float64) (rest string, found bool) {
	if before, after, found := strings.Cut(text, message); found || tolerance == 0 {
		return before + after, found
	}
	words, numbers := number.ReplaceAllString(message, "#"), number.FindAllString(message, -1)
search:
	for line := range strings.Lines(text) {
		if number.ReplaceAllString(line, "#") != words {
			continue
		}
		for i, v := range number.FindAllString(line, -1) {
			a, _ := strconv.ParseFloat(v, 64)
			b, _ := strconv.ParseFloat(numbers[i], 64)
			if math.Abs(a-b) > tolerance {
				continue search
			}
		}
		before, after, _ := strings.Cut(text, line)
		return before + after, true
	}
	return text, false
}

// compareMessages is [CompareMessages] with a tolerance for the numbers.
//
// Parameters:
//   - text, ignored, args: refer to CompareMessages.
//   - tolerance: the largest difference of a number.
func compareMessages(t *testing.T, text string, ignored *regexp.Regexp, tolerance float64, args []string) {
	t.Run(text, func(t *testing.T) {
		t.Parallel()
		all := append([]string{"-loglevel", "info", "-nostats"}, args...)
		command := reftest.Command(t, append(all, "-filter_complex_threads", "1", "-filter_complex", text+"[out]", "-map", "[out]", "-f", "null", "-")...)
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, output)
		}
		want := address.ReplaceAllString(string(output), "[$1] ")
		if ignored != nil {
			want = ignored.ReplaceAllString(want, "")
		}

		var messages []string
		g, sink, err := newGraph(&avfilter.Graph{
			Log: func(c *avfilter.Context, text string) { messages = append(messages, "["+c.Name+"] "+text+"\n") },
		}, text, avfilter.Formats{})
		if err != nil {
			t.Fatal(err)
		}
		for err == nil {
			var frame *avutil.Frame
			if frame, err = sink.Read(); err == nil {
				frame.Release()
			}
		}
		g.Close()
		if len(messages) == 0 {
			t.Fatal("the filter shows no messages")
		}
		for _, message := range messages {
			if ignored != nil && ignored.MatchString(message) {
				continue
			}
			rest, found := cutMessage(want, message, tolerance)
			if !found {
				t.Fatalf("FFmpeg does not show %q, but\n%s", message, want)
			}
			want = rest
		}
		if strings.Contains(want, "[Parsed_") {
			t.Errorf("FFmpeg also shows\n%s", want)
		}
	})
}
