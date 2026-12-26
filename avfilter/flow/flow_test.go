// tests of the filters that control the streams of a graph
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

package flow_test

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avsuite-go/ffmpeg/avfilter"
	_ "github.com/avsuite-go/ffmpeg/avfilter/flow"
	_ "github.com/avsuite-go/ffmpeg/avfilter/sound"
	_ "github.com/avsuite-go/ffmpeg/avfilter/source"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/filtertest"
)

// read runs a graph and gives each frame to a function.
//
// Parameters:
//   - text: the description of the graph.
//   - use: gets the frame. The frame is valid only during the call.
//
// The result contains the messages of the filters.
func read(t *testing.T, text string, use func(frame *avutil.Frame)) (messages []string) {
	t.Helper()
	g, sink, err := filtertest.NewGraph(text, avfilter.Formats{})
	if err != nil {
		t.Fatal(err)
	}
	g.Log = func(_ *avfilter.Context, text string) { messages = append(messages, text) }
	for {
		frame, err := sink.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		use(frame)
		frame.Release()
	}
	g.Close()
	return messages
}

// TestPace examines the moments at which the filters send the frames.
func TestPace(t *testing.T) {
	const cue = 946684800_500000 // The clock in the test starts 0.5 s before this moment.
	for _, test := range []struct {
		graph string
		want  []int // The moments of the frames, in milliseconds.
	}{
		{"color=r=10:d=0.5,realtime", []int{0, 100, 200, 300, 400}},
		{"color=r=10:d=0.5,realtime=speed=0.5", []int{0, 200, 400, 600, 800}},
		{"color=r=10:d=0.5,setpts='N+20*gt(N,1)',realtime=limit=1", []int{0, 100, 100, 200, 300}},
		{"anullsrc=r=1000:n=100:d=0.3,arealtime", []int{0, 100, 200}},
		{fmt.Sprintf("color=r=10:d=0.5,cue=%d", cue), []int{500, 500, 500, 500, 500}},
		{fmt.Sprintf("color=r=10:d=0.5,cue=%d:preroll=0.2:buffer=0.1", cue), []int{0, 0, 500, 500, 500}},
		{fmt.Sprintf("color=r=10:d=0.5,cue=%d:preroll=0.2:buffer=100", cue), []int{0, 0, 500, 500, 500}},
		{"anullsrc=r=1000:n=100:d=0.3,acue=1", []int{0, 0, 0}},
	} {
		t.Run(test.graph, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				var got []int
				messages := read(t, test.graph, func(*avutil.Frame) { got = append(got, int(time.Since(start).Milliseconds())) })
				if !slices.Equal(got, test.want) {
					t.Errorf("the frames come after %d ms, want %d ms", got, test.want)
				}
				if jumps := strings.Contains(test.graph, "limit"); jumps &&
					!slices.Equal(messages, []string{"time discontinuity detected: 2100000 us, resetting"}) || !jumps && messages != nil {
					t.Errorf("the messages are %q", messages)
				}
			})
		})
	}
}

// TestBench measures a filter that needs a known time for each frame.
func TestBench(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		messages := read(t, "color=r=10:d=0.3,bench,realtime,bench=stop", func(frame *avutil.Frame) {
			if frame.Metadata.Len() != 0 {
				t.Error("the time of the start stays in the metadata")
			}
		})
		want := []string{
			"t:0.000000 avg:0.000000 max:0.000000 min:0.000000",
			"t:0.100000 avg:0.050000 max:0.100000 min:0.000000",
			"t:0.100000 avg:0.066666 max:0.100000 min:0.000000",
		}
		if !slices.Equal(messages, want) {
			t.Errorf("got %q, want %q", messages, want)
		}
	})
}

// TestStreamSelectOutputs uses several outputs. FFmpeg 9.1 stops with a failed assertion for them.
func TestStreamSelectOutputs(t *testing.T) {
	var got []string
	read(t, "color=red:r=10:d=0.3[a];color=blue:r=20:d=0.3[b];[a][b]streamselect=map=1 0[x][y];[y][x]interleave", func(frame *avutil.Frame) {
		got = append(got, fmt.Sprintf("%d:%d", frame.PTS/1000, frame.Data[0][0]))
	})
	// The time base of the first output is 1/10 s, as for its input. Thus its times can be equal.
	want := "0:81 0:41 50:41 100:81 100:81 100:41 150:41 200:81 200:81 200:41"
	if text := strings.Join(got, " "); !strings.HasPrefix(text, want) {
		t.Errorf("got %s, want %s", text, want)
	}
}

// TestSegmentClosedOutput closes the first output before the end of its part. The second part must be complete.
func TestSegmentClosedOutput(t *testing.T) {
	count := 0
	read(t, "color=r=10:d=1,segment=frames=5[a][b];[a]trim=end_frame=2[c];[c][b]concat", func(*avutil.Frame) { count++ })
	if count != 7 {
		t.Errorf("got %d frames, want 7", count)
	}
}

// TestSideData examines the selection and the removal of additional information.
func TestSideData(t *testing.T) {
	for _, test := range []struct {
		options string
		want    string // The information of the frames that stay.
	}{
		{"type=SKIP_SAMPLES", "[Skip samples Downmix Matrix] [Skip samples]"},
		{"select:37", "[Skip samples Downmix Matrix]"},
		{"type=ICC_PROFILE", ""},
		{"delete:SKIP_SAMPLES", "[Downmix Matrix] [] []"},
		{"delete:PANSCAN", "[Skip samples Downmix Matrix] [Skip samples] []"},
		{"delete", "[] [] []"},
	} {
		if got := runSideData(t, test.options); got != test.want {
			t.Errorf("%s: got %q, want %q", test.options, got, test.want)
		}
	}
}

// runSideData sends three audio frames with different information through the filter asidedata. The result shows the
// information of the frames that stay.
//
// Parameters:
//   - options: the options of the filter.
func runSideData(t *testing.T, options string) string {
	g := &avfilter.Graph{}
	defer g.Close()
	layout := avutil.DefaultLayout(1)
	source, err := g.AddSource("in", avfilter.Properties{
		Type: avutil.MediaAudio, TimeBase: avutil.Rational{Num: 1, Den: 8000}, SampleFormat: avutil.SampleS16, SampleRate: 8000, Layout: layout,
	})
	if err != nil {
		t.Fatal(err)
	}
	inputs, outputs, err := g.Parse("asidedata=" + options)
	if err != nil {
		t.Fatal(err)
	}
	sink, err := g.AddSink("out", avutil.MediaAudio, avfilter.Formats{})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(
		avfilter.Connect(source.Context(), 0, inputs[0].Filter, inputs[0].Index),
		avfilter.Connect(outputs[0].Filter, outputs[0].Index, sink.Context(), 0),
		g.Configure(),
	); err != nil {
		t.Fatal(err)
	}
	skip, matrix := avutil.SkipSamples{}, avutil.DownmixMatrix{}
	for i, list := range []avutil.FrameDataList{{skip, matrix}, {skip}, nil} {
		frame := &avutil.Frame{SampleFormat: avutil.SampleS16, SampleRate: 8000, Layout: layout, Samples: 9, PTS: int64(i * 9), SideData: list}
		frame.AllocateAudio()
		if err := source.Write(frame); err != nil {
			t.Fatal(err)
		}
	}
	source.Finish(27)
	var lists []string
	for frame, err := sink.Read(); err == nil; frame, err = sink.Read() {
		names := []string{}
		for _, data := range frame.SideData {
			names = append(names, data.FrameDataName())
		}
		lists = append(lists, fmt.Sprint(names))
		frame.Release()
	}
	return strings.Join(lists, " ")
}

// TestOptionErrors examines the options that are not correct.
func TestOptionErrors(t *testing.T) {
	for _, text := range []string{
		"color,segment", "color,segment=frames=1:timestamps=1", "color,segment=frames=1|x", "anullsrc,asegment=samples=1||2",
		"color,sidedata", "color,sidedata=select:NOTHING", "color[a];color[b];[a][b]streamselect", "color[a];color[b];[a][b]streamselect=map=2",
		"color[a];color[b];[a][b]streamselect=map=x", "color[a];color[b];[a][b]streamselect=map=0 0 0", "color,perms=5", "color,realtime=speed=0",
	} {
		g, _, err := filtertest.NewGraph(text, avfilter.Formats{})
		if err == nil {
			t.Errorf("%s: no error", text)
		}
		g.Close()
	}
}
