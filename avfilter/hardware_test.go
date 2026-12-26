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
	"errors"
	"testing"

	"github.com/avsuite-go/ffmpeg/avfilter"
	_ "github.com/avsuite-go/ffmpeg/avfilter/flow"
	_ "github.com/avsuite-go/ffmpeg/avfilter/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/hardwaretest"
)

// TestCropInDevice checks that the filter crop does not change the size of a frame in a device. It only marks the area.
func TestCropInDevice(t *testing.T) {
	memory, err := avutil.DeviceTypeByName("memory")
	if err != nil {
		t.Fatal(err)
	}
	device, err := memory.OpenDevice("", nil)
	if err != nil {
		t.Fatal(err)
	}
	graph := &avfilter.Graph{Device: device}
	defer func() {
		graph.Close()
		device.Release()
		if err := hardwaretest.Leaks(); err != nil {
			t.Error(err)
		}
	}()
	inputs, outputs, err := graph.Parse("hwupload,format=vulkan,crop=32:16:9:5,crop=16:8")
	if err != nil {
		t.Fatal(err)
	}
	source, err := graph.AddSource("in", avfilter.Properties{
		Type: avutil.MediaVideo, TimeBase: avutil.Rational{Num: 1, Den: 25}, PixelFormat: avutil.PixelFormatYUV420P, Width: 64, Height: 48,
	})
	if err != nil {
		t.Fatal(err)
	}
	sink, err := graph.AddSink("out", avutil.MediaVideo, avfilter.Formats{})
	if err != nil {
		t.Fatal(err)
	}
	err = errors.Join(avfilter.Connect(source.Context(), 0, inputs[0].Filter, inputs[0].Index),
		avfilter.Connect(outputs[0].Filter, outputs[0].Index, sink.Context(), 0))
	if err == nil {
		err = graph.Configure()
	}
	if err != nil {
		t.Fatal(err)
	}
	if p := sink.Properties(); p.Width != 64 || p.Height != 48 || p.Pool == nil || p.Pool.Contents != avutil.PixelFormatYUV420P {
		t.Errorf("the properties of the output are %+v", p)
	}
	frame, err := source.Context().Outputs[0].NewVideoFrame()
	if err != nil {
		t.Fatal(err)
	}
	frame.PTS = 0
	if err := source.Write(frame); err != nil {
		t.Fatal(err)
	}
	result, err := sink.Read()
	if err != nil {
		t.Fatal(err)
	}
	defer result.Release()
	// The second area is relative to the full frame, as in FFmpeg: its position is the center of 64x48.
	want := avutil.Crop{Left: 8 + 24, Top: 4 + 20}
	want.Right = 64 - want.Left - (64 - 8 - 32) - 16
	want.Bottom = 48 - want.Top - (48 - 4 - 16) - 8
	if result.Crop != want || result.Width != 64 {
		t.Errorf("the area is %+v instead of %+v", result.Crop, want)
	}
}
