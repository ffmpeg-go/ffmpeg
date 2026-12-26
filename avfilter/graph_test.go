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
// Package reftest runs the C version of FFmpeg, so that tests can compare the port with it.

package avfilter_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/filtertest"
)

// TestGraphErrors checks that incorrect descriptions give an error with the cause.
func TestGraphErrors(t *testing.T) {
	for text, want := range map[string]string{
		"nofilter":                           "no such filter: 'nofilter'",
		"testsrc=wrong=1":                    "wrong",
		"testsrc=d=x":                        "d",
		"testsrc=s=10x10,crop=20:20":         "20x20",
		"testsrc,volume":                     "media type",
		"testsrc[a":                          "[a",
		"testsrc,setpts=foo":                 "foo",
		"testsrc,crop=100:100:enable='1'":    "enable",
		"testsrc[a];[b]null":                 "outputs",
		"testsrc=s=0x10":                     "0x10",
		"sine,aeval=0|0|0:c=stereo":          "3 expressions",
		"color=c=nocolor":                    "nocolor",
		"testsrc=d=1,split=2[a][b];[a][b]no": "no such filter",
		"sine,pan":                           "needs a channel layout",
		"sine,pan=stereo|c2=c0":              "does not exist in the layout",
		"sine,pan=stereo|c0=c0|FL=c0":        "out channel 0 twice",
		"sine,pan=stereo|c0=c0+c0":           "in channel 0 twice",
		"sine,pan=stereo|c0=c0+FR":           "mix named and numbered",
		"sine,pan=stereo|c0/c0":              "Syntax error after channel name",
		"sine,pan=stereo|c0=c0 c1":           "Syntax error near",
		"sine,pan=stereo|c0=0.5*x":           "Expected channel name",
		"sine,channelmap":                    "layout is not set",
		"sine,channelmap=0|1|2:stereo":       "does not match the number",
		"sine,channelmap=0-FL|1-FL:stereo":   "twice in output layout",
		"sine,channelmap=0-FC|1-FL:stereo":   "does not have the channel",
		"sine,channelmap=0-FL|FR:stereo":     "Failed to parse",
		"sine,channelmap=3":                  "input channel #3 not available",
		"sine,channelmap=FR":                 "input channel 'FR' not available",
	} {
		t.Run(text, func(t *testing.T) {
			g, _, err := filtertest.NewGraph(text, avfilter.Formats{})
			defer g.Close()
			if err == nil {
				t.Fatal("there is no error")
			}
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the error %q does not contain %q", err, want)
			}
		})
	}
}

// TestSourceSink checks a graph that gets its frames from the program, and a sink with a constant frame size.
func TestSourceSink(t *testing.T) {
	g := &avfilter.Graph{}
	defer g.Close()
	layout := avutil.DefaultLayout(1)
	source, err := g.AddSource("in", avfilter.Properties{
		Type: avutil.MediaAudio, TimeBase: avutil.Rational{Num: 1, Den: 8000},
		SampleFormat: avutil.SampleS16, SampleRate: 8000, Layout: layout,
	})
	if err != nil {
		t.Fatal(err)
	}
	inputs, outputs, err := g.Parse("anull")
	if err != nil {
		t.Fatal(err)
	}
	sink, err := g.AddSink("out", avutil.MediaAudio, avfilter.Formats{})
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		avfilter.Connect(source.Context(), 0, inputs[0].Filter, inputs[0].Index),
		avfilter.Connect(outputs[0].Filter, outputs[0].Index, sink.Context(), 0),
		g.Configure(),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	sink.SetFrameSize(100)
	if _, err := sink.Read(); err != avfilter.ErrAgain {
		t.Fatalf("Read of an empty graph: error %v, want ErrAgain", err)
	}
	if source.Requests() == 0 {
		t.Error("the source got no request")
	}

	const frames, samples = 7, 33
	value := int16(0)
	for i := range frames {
		frame := &avutil.Frame{SampleFormat: avutil.SampleS16, SampleRate: 8000, Layout: layout, Samples: samples, PTS: int64(i * samples)}
		frame.AllocateAudio()
		for j := range avutil.View[int16](frame.Data[0]) {
			avutil.View[int16](frame.Data[0])[j] = value
			value++
		}
		if err := source.Write(frame); err != nil {
			t.Fatal(err)
		}
	}
	source.Finish(frames * samples)

	next := 0
	for _, want := range []int{100, 100, 31} {
		frame, err := sink.Read()
		if err != nil {
			t.Fatal(err)
		}
		if frame.Samples != want || frame.PTS != int64(next) {
			t.Fatalf("got %d samples at %d, want %d at %d", frame.Samples, frame.PTS, want, next)
		}
		for _, v := range avutil.View[int16](frame.Data[0])[:want] {
			if int(v) != next {
				t.Fatalf("sample %d is %d", next, v)
			}
			next++
		}
	}
	if _, err := sink.Read(); err != io.EOF {
		t.Errorf("Read at the end: error %v, want io.EOF", err)
	}
}

// TestCommand sends commands to the filters of a graph.
func TestCommand(t *testing.T) {
	g, _, err := filtertest.NewGraph("color=s=8x8:d=1,hue=h=20,scale=8:8", avfilter.Formats{})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	for _, test := range []struct {
		target, name, value string
		ok, unknown         bool
	}{
		{"hue", "h", "30", true, false},
		{"hue", "ping", "", true, false},
		{"hue", "enable", "0", true, false},
		{"all", "s", "2", true, false},
		{"hue", "s", "(", false, false},
		{"hue", "enable", "(", false, false},
		{"scale", "enable", "0", false, false},
		{"scale", "w", "4", false, true},
		{"hue", "x", "1", false, true},
		{"negate", "enable", "0", false, true},
	} {
		err := g.Command(test.target, test.name, test.value)
		if (err == nil) != test.ok || errors.Is(err, avfilter.ErrNoCommand) != test.unknown {
			t.Errorf("%s %s %q: %v", test.target, test.name, test.value, err)
		}
	}
}

// BenchmarkGraph measures complete graphs with one second of video or audio.
func BenchmarkGraph(b *testing.B) {
	for _, text := range []string{
		"color=s=1280x720:d=1,pad=1300:740:10:10",
		"color=s=1280x720:d=1,crop=640:360",
		"color=s=1280x720:d=1,hflip",
		"color=s=1280x720:d=1,vflip",
		"testsrc2=s=1280x720:d=1",
		"color=s=1280x720:d=1,format=yuva420p[a];color=s=1280x720:d=1[b];[b][a]overlay",
		"color=s=1280x720:d=1,transpose",
		"color=s=1280x720:d=1,fade=n=100",
		"color=s=1280x720:d=1,negate",
		"color=s=1280x720:d=1,lutyuv=y=negval",
		"color=s=1280x720:d=1,select='lt(scene,2)'",
		"color=s=1280x720:d=1,drawbox=10:10:900:500:red@0.5",
		"color=s=1280x720:d=1,drawgrid=w=100:h=100:c=red@0.5",
		"sine=d=1:r=48000,volume=0.5",
		"sine=d=1:r=48000,atempo=1.5",
		"sine=d=1:r=48000,aformat=fltp,asplit[a][b];[a][b]amix",
	} {
		b.Run(text, func(b *testing.B) {
			for b.Loop() {
				g, sink, err := filtertest.NewGraph(text, avfilter.Formats{})
				for err == nil {
					var frame *avutil.Frame
					if frame, err = sink.Read(); err == nil {
						frame.Release()
					}
				}
				g.Close()
				if err != io.EOF {
					b.Fatal(err)
				}
			}
		})
	}
}
