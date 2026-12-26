// Test of the descriptions of the information about video frames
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
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// TestDescribe compares the descriptions with the texts that the filters of FFmpeg show.
func TestDescribe(t *testing.T) {
	stereo := NewStereo3D(StereoTopBottom)
	stereo.Flags, stereo.Baseline, stereo.FieldOfView = 1, 65000, SideRational{180, 2}
	display := NewMasteringDisplay()
	display.HasLuminance, display.MinLuminance, display.MaxLuminance = 1, SideRational{1, 10000}, SideRational{1000, 1}
	display.Primaries[2][0], display.WhitePoint[1] = SideRational{3, 20}, SideRational{0, 0}
	user := FrameUserData{Data: "\x08\x6f\x36\x93\xb7\xb3\x4f\x2c\x96\x53\x21\x49\x2f\xee\xe5\xb8Hi\x00"}
	surround := avutil.Frame{Layout: avutil.LayoutFromMask(7)}
	for _, test := range []struct {
		data    avutil.FrameDescriber
		options avutil.DescribeOptions
		want    string
	}{
		{data: FrameStereo3D{Stereo3D: stereo}, want: "type - top and bottom (inverted), view - packed, primary_eye - none, baseline: 65000, horizontal_field_of_view: 90.000"},
		{data: FrameDisplayMatrix{DisplayMatrix: NewRotation(90)}, want: "rotation of -90.00 degrees"},
		{data: FrameDisplayMatrix{}, want: "rotation of nan degrees"},
		{data: FrameAmbientViewing{AmbientViewing: AmbientViewing{SideRational{3, 2}, SideRational{1, 4}, SideRational{1, 3}}},
			want: "ambient_illuminance=1.500000, ambient_light_x=0.250000, ambient_light_y=0.333333"},
		{data: FrameMasteringDisplay{MasteringDisplay: display}, want: "has_primaries:0 has_luminance:1 r(0.0000,0.0000) g(0.0000,0.0000) " +
			"b(0.1500 0.0000) wp(0.0000,   nan) min_luminance=0.000100, max_luminance=1000.000000"},
		{data: FrameContentLight{ContentLight: ContentLight{1000, 400}}, want: "MaxCLL=1000, MaxFALL=400"},
		{data: FrameGainMap{GainMap: GainMap{ChannelCount: 1, BaseRoom: SideRational{0, 1}, AlternateRoom: SideRational{5, 2}, Channels: [3]GainMapChannel{
			{SideRational{-1, 1}, SideRational{3, 2}, SideRational{1, 1}, SideRational{1, 64}, SideRational{1, 8}}}}},
			want: "version=0, nb_channels=1, use_base_color_space=0, base_hdr_headroom=0.000000, alternate_hdr_headroom=2.500000, channels={ " +
				"{ gain_map_min=-1.000000, gain_map_max=1.500000, gamma=1.000000, base_offset=0.015625, alternate_offset=0.125000 } }"},
		{data: FrameActiveFormat{Format: 8}, want: "value of 8"},
		{data: FrameCaptions{Data: "123456"}, want: "(6 bytes)"},
		{data: FrameEnhancement{Data: "1234"}, want: "(4 bytes)"},
		{data: user, want: "UUID=086f3693-b7b3-4f2c-9653-21492feee5b8\nUser Data=486900\n"},
		{data: user, options: avutil.DescribeOptions{Characters: true}, want: "UUID=086f3693-b7b3-4f2c-9653-21492feee5b8\nUser Data=Hi\\x00\n"},
		{data: FrameUserData{Data: "short"}, want: "invalid data (5 < UUID(16-bytes))"},
		{data: FrameTimecodes{Count: 2}, options: avutil.DescribeOptions{Rate: avutil.Rational{Num: 25, Den: 1}}, want: "timecode - 00:00:00:00, timecode - 00:00:00:00"},
		{data: avutil.MatrixEncodingDPLII, want: "matrix encoding: Dolby Pro Logic II"},
		{data: avutil.DownmixInfo{Preferred: avutil.DownmixLtRt, Center: 0.5, LowFrequency: 0.25}, want: "downmix: preferred downmix type - Lt/Rt " +
			"Mix levels: center 0.500000 (0.000000 ltrt) - surround 0.000000 (0.000000 ltrt) - lfe 0.250000"},
		{data: avutil.DownmixMatrix{Type: avutil.DownmixLoRo, Channels: 3, Levels: [2][8]float64{{1, 0, 0.5}, {0, 1, 0.5}}},
			want: "downmix matrix: downmix type - Lo/Ro\n[FL] = { .FL = 1.000000, .FR = 0.000000, .FC = 0.500000, },\n" +
				"[FR] = { .FL = 0.000000, .FR = 1.000000, .FC = 0.500000, }"},
		{data: avutil.DownmixMatrix{Channels: 2}, want: "downmix matrix: invalid data"},
	} {
		if got := test.data.Describe(&surround, test.options); got != test.want {
			t.Errorf("%s: got %q, want %q", test.data.FrameDataName(), got, test.want)
		}
	}
}
