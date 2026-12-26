// selection and removal of the additional information of frames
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

// Ported to Go from libavfilter/f_sidedata.c in FFmpeg 9.1.

package flow

import (
	"errors"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// frameDataTypes contains the types of additional information in the order of their numbers in FFmpeg. The option name is
// empty if the filter of FFmpeg has no name for the type. The data name is the result of [avutil.FrameData.FrameDataName]. It
// is empty for the types that this library does not have yet.
var frameDataTypes = []struct{ option, data string }{
	{"PANSCAN", ""},
	{"A53_CC", "ATSC A53 Part 4 Closed Captions"},
	{"STEREO3D", "Stereo 3D"},
	{"MATRIXENCODING", "AVMatrixEncoding"},
	{"DOWNMIX_INFO", "Metadata relevant to a downmix procedure"},
	{"REPLAYGAIN", ""},
	{"DISPLAYMATRIX", "3x3 displaymatrix"},
	{"AFD", "Active format description"},
	{"MOTION_VECTORS", "Motion vectors"},
	{"SKIP_SAMPLES", "Skip samples"},
	{"AUDIO_SERVICE_TYPE", ""},
	{"MASTERING_DISPLAY_METADATA", "Mastering display metadata"},
	{"GOP_TIMECODE", ""},
	{"SPHERICAL", ""},
	{"CONTENT_LIGHT_LEVEL", "Content light level metadata"},
	{"ICC_PROFILE", "ICC profile"},
	{"S12M_TIMECODE", "SMPTE 12-1 timecode"},
	{"DYNAMIC_HDR_PLUS", ""},
	{"REGIONS_OF_INTEREST", "Regions Of Interest"},
	{"VIDEO_ENC_PARAMS", "Video encoding parameters"},
	{"SEI_UNREGISTERED", "H.26[45] User Data Unregistered SEI message"},
	{"FILM_GRAIN_PARAMS", ""},
	{"DETECTION_BBOXES", ""},
	{"DOVI_RPU_BUFFER", ""},
	{"DOVI_METADATA", "Dolby Vision Metadata"},
	{"DYNAMIC_HDR_VIVID", ""},
	{"AMBIENT_VIEWING_ENVIRONMENT", "Ambient viewing environment"},
	{"VIDEO_HINT", ""},
	{"", "LCEVC NAL data"},
	{"", ""}, // The number of the view.
	{"", ""}, // The 3D reference displays.
	{"", ""}, // The EXIF metadata.
	{"", ""}, // The SMPTE 2094-50 metadata.
	{"", ""}, // The mix gain of IAMF.
	{"", ""}, // The information for the demixer of IAMF.
	{"", ""}, // The gain for the reconstruction of IAMF.
	{"", ""}, // The colors of a camera.
	{"", "Downmix Matrix"},
	{"GAIN_MAP_PARAMS", "Gain map parameters"},
}

func init() {
	names := map[string]int{"S12M_TIMECOD": 16, "DETECTION_BOUNDING_BOXES": 22} // Older names.
	for i, t := range frameDataTypes {
		if t.option != "" {
			names[t.option] = i
		}
	}
	for _, v := range []variant{
		{"sidedata", "Manipulate video frame side data.", avfilter.VideoPads},
		{"asidedata", "Manipulate audio frame side data.", avfilter.AudioPads},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Options: []string{"mode", "type"}, Timeline: avfilter.GenericTimeline,
			Inputs: v.pads, Outputs: v.pads, KeepsSamples: true,
			New: func(_ *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				deletes := o.NamedInt("mode", 0, 0, 1, map[string]int{"select": 0, "delete": 1}) == 1
				index := o.NamedInt("type", -1, -1, math.MaxInt32, names)
				if index < 0 {
					if !deletes {
						return nil, errors.New("the option type is necessary for this mode")
					}
					return dataRemover{func(avutil.FrameData) bool { return true }}, nil
				}
				matches := func(avutil.FrameData) bool { return false }
				if index < len(frameDataTypes) && frameDataTypes[index].data != "" {
					name := frameDataTypes[index].data
					matches = func(d avutil.FrameData) bool { return d.FrameDataName() == name }
				}
				if deletes {
					return dataRemover{matches}, nil
				}
				return dataSelector{matches}, nil
			},
		})
	}
}

// dataMatcher finds additional information. It returns true for each value that has the type of the option.
type dataMatcher func(avutil.FrameData) bool

// dataSelector sends only the frames that have the information.
type dataSelector struct{ matches dataMatcher }

// FilterFrame implements [avfilter.FrameFilter].
func (s dataSelector) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if !slices.ContainsFunc(frame.SideData, s.matches) {
		frame.Release()
		return nil
	}
	return in.Dst.Outputs[0].Push(frame)
}

// dataRemover removes the information from all frames.
type dataRemover struct{ matches dataMatcher }

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (r dataRemover) ConfigureOutput(out *avfilter.Link) error {
	out.SideData = r.without(out.SideData)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (r dataRemover) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	frame.SideData = r.without(frame.SideData)
	return in.Dst.Outputs[0].Push(frame)
}

// without returns a new list without the information.
//
// Parameters:
//   - list: the list. Its memory does not change, because other frames can use it.
func (r dataRemover) without(list avutil.FrameDataList) avutil.FrameDataList {
	return slices.DeleteFunc(slices.Clone(list), r.matches)
}
