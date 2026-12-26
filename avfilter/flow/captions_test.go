// tests of the filters that distribute closed captions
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
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avfilter"
	_ "github.com/avsuite-go/ffmpeg/avfilter/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

const (
	captionPictures = 12
	captionStart    = "\x00\x00\x01\xB2GA94\x03" // The start of the user data with captions in an MPEG-2 picture.
	pictureCoding   = "\x00\x00\x01\xB5\x8F"     // The start of the header before the user data.
)

// captionList returns the captions of a test picture. The number of captions and their types are different in each picture.
//
// Parameters:
//   - picture: the index of the picture.
func captionList(picture int) (list string) {
	for i := range picture * 11 % 32 {
		list += string([]byte{0xF8 | byte((picture+i*i)&7), 0x20 | byte(picture), 0x40 | byte(i)})
	}
	return list
}

// referenceCaptions returns the captions of each output picture of a filter in FFmpeg.
//
// Parameters:
//   - graph: the description of the filter.
func referenceCaptions(t *testing.T, graph string) (lists []string) {
	encoded := reftest.FFmpeg(t, "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=s=64x64:r=30,trim=end_frame=%d", captionPictures),
		"-c:v", "mpeg2video", "-g", "1", "-f", "mpeg2video", "-")
	parts := bytes.Split(encoded, []byte(pictureCoding))
	if len(parts) != captionPictures+1 {
		t.Fatalf("got %d pictures", len(parts)-1)
	}
	stream := parts[0]
	for i, part := range parts[1:] {
		const rest = 4 // The number of bytes in the header after its start.
		list := captionList(i)
		stream = slices.Concat(stream, []byte(pictureCoding), part[:rest])
		if list != "" {
			stream = slices.Concat(stream, []byte(captionStart), []byte{byte(len(list)/3) | 0x40, 0xFF}, []byte(list), []byte{0xFF})
		}
		stream = append(stream, part[rest:]...)
	}
	path := filepath.Join(t.TempDir(), "captions.m2v")
	if err := os.WriteFile(path, stream, 0o600); err != nil {
		t.Fatal(err)
	}
	encoded = reftest.FFmpeg(t, "-r", "30", "-i", path, "-vf", graph, "-c:v", "mpeg2video", "-g", "1", "-f", "mpeg2video", "-")
	for _, part := range bytes.Split(encoded, []byte(pictureCoding))[1:] {
		list := ""
		if _, data, found := bytes.Cut(part, []byte(captionStart)); found {
			list = string(data[2:][:3*int(data[0]&31)])
		}
		lists = append(lists, list)
	}
	return lists
}

// captionAdder is a filter that adds the captions of [captionList].
type captionAdder struct {
	context *avfilter.Context
	picture int
}

// FilterFrame implements [avfilter.FrameFilter].
func (a *captionAdder) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if list := captionList(a.picture); list != "" {
		frame.SideData = avutil.SetFrameData(frame.SideData, avcodec.FrameCaptions{Data: list})
	}
	a.picture++
	return a.context.Outputs[0].Push(frame)
}

// TestCaptions compares the captions in the output of the filters that change the frame rate with the captions from FFmpeg.
func TestCaptions(t *testing.T) {
	avfilter.Register(&avfilter.Descriptor{
		Name: "addtestcaptions", Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
			return &captionAdder{context: c}, nil
		},
	})
	for _, graph := range []string{"ccrepack", "fps=60", "fps=30", "fps=24", "fps=50", "yadif", "yadif=1", "bwdif=0:0", "bwdif"} {
		t.Run(graph, func(t *testing.T) {
			var got []string
			read(t, fmt.Sprintf("testsrc2=s=64x64:r=30,trim=end_frame=%d,addtestcaptions,%s", captionPictures, graph), func(frame *avutil.Frame) {
				captions, _ := avutil.FindFrameData[avcodec.FrameCaptions](frame.SideData)
				got = append(got, captions.Data)
			})
			if want := referenceCaptions(t, graph); !slices.Equal(got, want) {
				t.Errorf("got the captions\n%x\nwant\n%x", got, want)
			}
		})
	}
}
