// Test of the side data that applies to streams and to frames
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

package avcodec

import (
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// frameDecoder is a decoder that sends one frame.
type frameDecoder struct {
	Decoder
	frame avutil.Frame
}

// Decode implements [Decoder].
func (d *frameDecoder) Decode(_ *Packet, emit func(*avutil.Frame) error) error { return emit(&d.frame) }

// Exported implements [Exporter].
func (d *frameDecoder) Exported() []ExportedValue { return []ExportedValue{{"name", "value"}} }

// TestCommonData examines the side data that a decoder copies from the stream to a frame, and the way back.
func TestCommonData(t *testing.T) {
	var stream SideDataList
	stream.Set(SideDisplayMatrix, PackSideData(NewRotation(90)))
	stream.Set(SideContentLightLevel, PackSideData(ContentLight{1000, 400}))
	stream.Set(SideCPBProperties, []byte{1})
	own := &frameDecoder{frame: avutil.Frame{SideData: avutil.FrameDataList{FrameContentLight{ContentLight: ContentLight{5, 6}}}}}
	d := describe(own, stream)
	want := avutil.FrameDataList{FrameDisplayMatrix{DisplayMatrix: NewRotation(90)}, FrameContentLight{ContentLight: ContentLight{5, 6}}}
	_ = d.Decode(nil, func(f *avutil.Frame) error {
		if !slices.Equal(f.SideData, want) {
			t.Errorf("got %v, want %v", f.SideData, want)
		}
		return nil
	})
	if e, found := DecoderAs[Exporter](d); !found || len(e.Exported()) != 1 {
		t.Error("the interface of the decoder is not available")
	}
	if _, found := DecoderAs[SizeFinder](d); found {
		t.Error("the decoder has an interface that it does not have")
	}
	if describe(own, nil) != Decoder(own) {
		t.Error("a stream without side data got a different decoder")
	}

	result := SideDataList{{Type: SideDisplayMatrix, Data: []byte{7}}}
	result.AddFrameData(want)
	if len(result) != 2 || result.Get(SideDisplayMatrix)[0] != 7 || !slices.Equal(result.Get(SideContentLightLevel), PackSideData(ContentLight{5, 6})) {
		t.Errorf("got the side data %v", result)
	}
}
