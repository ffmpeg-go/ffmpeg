// Side data that applies to streams and to frames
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

// Ported to Go from libavcodec/decode.c, libavcodec/encode.c and libavcodec/avcodec.c in FFmpeg 9.1.

package avcodec

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// commonData is a type of information that can apply to a full stream or to one frame.
type commonData struct {
	kind SideDataType
	// unpack converts the side data of a stream to the information of a frame.
	unpack func(data []byte) (value avutil.FrameData, correct bool)
	// pack finds the information in the list of a frame and converts it to the side data of a stream.
	pack func(list avutil.FrameDataList) (data []byte, found bool)
}

// newCommonData connects the two types of a kind of information.
//
// Parameters:
//   - kind: the type of the side data.
//   - toFrame, toStream: convert the contents.
func newCommonData[S any, F avutil.FrameData](kind SideDataType, toFrame func(S) F, toStream func(F) S) commonData {
	return commonData{
		kind: kind,
		unpack: func(data []byte) (avutil.FrameData, bool) {
			value, correct := UnpackSideData[S](data)
			return toFrame(value), correct
		},
		pack: func(list avutil.FrameDataList) ([]byte, bool) {
			value, found := avutil.FindFrameData[F](list)
			if !found {
				return nil, false
			}
			return PackSideData(toStream(value)), true
		},
	}
}

// allCommonData contains the types that decoders copy to the frames.
var allCommonData = []commonData{
	newCommonData(SideDisplayMatrix,
		func(m DisplayMatrix) FrameDisplayMatrix { return FrameDisplayMatrix{DisplayMatrix: m} },
		func(f FrameDisplayMatrix) DisplayMatrix { return f.DisplayMatrix }),
	newCommonData(SideStereo3D,
		func(s Stereo3D) FrameStereo3D { return FrameStereo3D{Stereo3D: s} },
		func(f FrameStereo3D) Stereo3D { return f.Stereo3D }),
	newCommonData(SideMasteringDisplay,
		func(d MasteringDisplay) FrameMasteringDisplay { return FrameMasteringDisplay{MasteringDisplay: d} },
		func(f FrameMasteringDisplay) MasteringDisplay { return f.MasteringDisplay }),
	newCommonData(SideContentLightLevel,
		func(l ContentLight) FrameContentLight { return FrameContentLight{ContentLight: l} },
		func(f FrameContentLight) ContentLight { return f.ContentLight }),
	newCommonData(SideAmbientViewing,
		func(v AmbientViewing) FrameAmbientViewing { return FrameAmbientViewing{AmbientViewing: v} },
		func(f FrameAmbientViewing) AmbientViewing { return f.AmbientViewing }),
}

// AddFrameData adds the information of a frame that can apply to a full stream. It does not replace side data in the list.
//
// Parameters:
//   - frame: the information of the frame.
func (l *SideDataList) AddFrameData(frame avutil.FrameDataList) {
	for _, c := range allCommonData {
		if data, found := c.pack(frame); found && !l.Has(c.kind) {
			l.Set(c.kind, data)
		}
	}
}

// describedDecoder adds the side data of the stream to each frame.
type describedDecoder struct {
	Decoder
	data []avutil.FrameData
}

// describe returns a decoder that adds the side data of the stream to the frames. If there is none, it returns the same
// decoder.
//
// Parameters:
//   - d: the decoder.
//   - stream: the side data.
func describe(d Decoder, stream SideDataList) Decoder {
	var list []avutil.FrameData
	for _, side := range stream {
		for _, c := range allCommonData {
			if c.kind != side.Type {
				continue
			}
			if value, correct := c.unpack(side.Data); correct {
				list = append(list, value)
			}
		}
	}
	if len(list) == 0 {
		return d
	}
	return &describedDecoder{Decoder: d, data: list}
}

// Decode implements [Decoder].
func (d *describedDecoder) Decode(packet *Packet, emit func(*avutil.Frame) error) error {
	return d.Decoder.Decode(packet, func(f *avutil.Frame) error {
		// The information in the coded data has priority.
		list := make(avutil.FrameDataList, 0, len(d.data)+len(f.SideData))
		for _, value := range d.data {
			same := func(own avutil.FrameData) bool { return own.FrameDataName() == value.FrameDataName() }
			if !slices.ContainsFunc(f.SideData, same) {
				list = append(list, value)
			}
		}
		f.SideData = append(list, f.SideData...)
		return emit(f)
	})
}

// Unwrap implements [wrapper].
func (d *describedDecoder) Unwrap() Decoder { return d.Decoder }

// Close implements [Closer].
func (d *describedDecoder) Close() { Close(d.Decoder) }
