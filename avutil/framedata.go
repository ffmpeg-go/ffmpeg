// Copyright (c) 2014 Tim Walker <tdskywalker@gmail.com>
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

// Ported to Go from libavutil/side_data.c, libavutil/downmix_info.h and libavutil/channel_layout.h in FFmpeg 9.1.

package avutil

import (
	"fmt"
	"strings"
)

// FrameData is information about a frame that only some codecs, filters and programs use. The types that implement it are
// small values that can be compared. A value never changes after it is on a frame.
type FrameData interface {
	// FrameDataName returns the name of the information, as FFmpeg shows it.
	FrameDataName() string
	// DependsOnChannels tells if the information is not valid after a change of the channel layout.
	DependsOnChannels() bool
}

// FrameDescriber is a [FrameData] that has a description for people. The filters showinfo and ashowinfo show it.
type FrameDescriber interface {
	FrameData
	// Describe returns the description, with the words of FFmpeg.
	//
	// Parameters:
	//   - frame: the frame that has the information.
	//   - o: the options.
	Describe(frame *Frame, o DescribeOptions) string
}

// DescribeOptions contains the options for the description of a [FrameDescriber].
type DescribeOptions struct {
	Rate Rational // The frame rate, for the calculation of timecodes.
	// Characters selects characters in place of hexadecimal numbers for data with an unknown syntax.
	Characters bool
}

// FrameDataList contains the additional information about a frame or about the frames of a link between filters. It has at
// most one value of each type. The methods never change the memory of a list, thus frames can share it.
type FrameDataList []FrameData

// FindFrameData returns the value with the type T, and tells if the list has one.
//
// Parameters:
//   - list: the list.
func FindFrameData[T FrameData](list FrameDataList) (value T, found bool) {
	for _, d := range list {
		if value, found = d.(T); found {
			return value, true
		}
	}
	return value, false
}

// SetFrameData returns a list with a new value. It replaces a value that has the same type.
//
// Parameters:
//   - list: the list.
//   - value: the value.
func SetFrameData[T FrameData](list FrameDataList, value T) FrameDataList {
	return append(RemoveFrameData[T](list), value)
}

// RemoveFrameData returns a new list without the value that has the type T.
//
// Parameters:
//   - list: the list.
func RemoveFrameData[T FrameData](list FrameDataList) FrameDataList {
	result := make(FrameDataList, 0, len(list)+1) // Usually, one value replaces the other value.
	for _, d := range list {
		if _, same := d.(T); !same {
			result = append(result, d)
		}
	}
	return result
}

// WithoutChannels returns a list without the values that depend on the channel layout.
func (l FrameDataList) WithoutChannels() FrameDataList {
	return l.without(FrameData.DependsOnChannels)
}

// SizeDependent is a [FrameData] that can be not valid after a change of the size of the picture.
type SizeDependent interface {
	FrameData
	// DependsOnSize tells if the information is not valid after a change of the size.
	DependsOnSize() bool
}

// WithoutSize returns a list without the values that depend on the size of the picture.
func (l FrameDataList) WithoutSize() FrameDataList {
	return l.without(func(d FrameData) bool {
		s, ok := d.(SizeDependent)
		return ok && s.DependsOnSize()
	})
}

// ColorDependent is a [FrameData] that can be not valid after a change of the primaries or of the transfer function.
type ColorDependent interface {
	FrameData
	// DependsOnColor tells if the information is not valid after a change of the colors.
	DependsOnColor() bool
}

// WithoutColor returns a list without the values that depend on the colors of the picture.
func (l FrameDataList) WithoutColor() FrameDataList {
	return l.without(func(d FrameData) bool {
		c, ok := d.(ColorDependent)
		return ok && c.DependsOnColor()
	})
}

// without returns a list without some of the values.
//
// Parameters:
//   - remove: tells if a value must not be in the result.
func (l FrameDataList) without(remove func(d FrameData) bool) FrameDataList {
	var result FrameDataList
	for _, d := range l {
		if !remove(d) {
			result = append(result, d)
		}
	}
	return result
}

// MatrixEncoding is the method that puts the surround channels into the channels of a signal.
type MatrixEncoding int

// These are the values of [MatrixEncoding].
const (
	MatrixEncodingNone MatrixEncoding = iota
	MatrixEncodingDolby
	MatrixEncodingDPLII
	MatrixEncodingDPLIIx
	MatrixEncodingDPLIIz
	MatrixEncodingDolbyEX
	MatrixEncodingDolbyHeadphone
)

// FrameDataName implements [FrameData].
func (MatrixEncoding) FrameDataName() string { return "AVMatrixEncoding" }

// DependsOnChannels implements [FrameData].
func (MatrixEncoding) DependsOnChannels() bool { return true }

// Describe implements [FrameDescriber].
func (e MatrixEncoding) Describe(*Frame, DescribeOptions) string {
	names := []string{"none", "Dolby Surround", "Dolby Pro Logic II", "Dolby Pro Logic IIx", "Dolby Pro Logic IIz", "Dolby EX", "Dolby Headphone"}
	if e < 0 || int(e) >= len(names) {
		return "matrix encoding: unknown"
	}
	return "matrix encoding: " + names[e]
}

// DownmixType is a method to mix many channels to stereo.
type DownmixType int

// These are the values of [DownmixType].
const (
	DownmixUnknown DownmixType = iota
	DownmixLoRo                // Usual stereo.
	DownmixLtRt                // Stereo for a decoder of Dolby Surround.
	DownmixDPLII               // Stereo for a decoder of Dolby Pro Logic II.
)

// String returns the name that FFmpeg shows.
func (t DownmixType) String() string {
	switch t {
	case DownmixLoRo:
		return "loro"
	case DownmixLtRt:
		return "ltrt"
	case DownmixDPLII:
		return "dplII"
	}
	return "unknown"
}

// title returns the usual name of the method.
func (t DownmixType) title() string {
	switch t {
	case DownmixLoRo:
		return "Lo/Ro"
	case DownmixLtRt:
		return "Lt/Rt"
	case DownmixDPLII:
		return "Dolby Pro Logic II"
	}
	return "unknown"
}

// DownmixInfo tells how the maker of a stream wants a program to mix the channels to stereo. The levels are factors.
type DownmixInfo struct {
	Preferred                DownmixType
	Center, Surround         float64 // The levels for a usual mix.
	CenterLtRt, SurroundLtRt float64 // The levels for the types DownmixLtRt and DownmixDPLII.
	LowFrequency             float64
}

// FrameDataName implements [FrameData].
func (DownmixInfo) FrameDataName() string { return "Metadata relevant to a downmix procedure" }

// DependsOnChannels implements [FrameData].
func (DownmixInfo) DependsOnChannels() bool { return true }

// Describe implements [FrameDescriber].
func (d DownmixInfo) Describe(*Frame, DescribeOptions) string {
	return Format("downmix: preferred downmix type - %s Mix levels: center %f (%f ltrt) - surround %f (%f ltrt) - lfe %f",
		d.Preferred.title(), d.Center, d.CenterLtRt, d.Surround, d.SurroundLtRt, d.LowFrequency)
}

// DownmixMatrix contains the levels with which the maker of a stream wants a program to mix the channels to stereo.
type DownmixMatrix struct {
	Type     DownmixType
	Channels int           // The number of channels of the frame.
	Levels   [2][8]float64 // The factors of the channels for the left and the right output.
}

// FrameDataName implements [FrameData].
func (DownmixMatrix) FrameDataName() string { return "Downmix Matrix" }

// DependsOnChannels implements [FrameData].
func (DownmixMatrix) DependsOnChannels() bool { return true }

// Describe implements [FrameDescriber].
func (m DownmixMatrix) Describe(frame *Frame, _ DescribeOptions) string {
	const start = "downmix matrix: "
	if m.Channels != frame.Layout.Channels {
		return start + "invalid data"
	}
	if m.Type == DownmixUnknown {
		return start + "downmix type - invalid data"
	}
	var rows [2]string
	for i, name := range []string{"FL", "FR"} {
		rows[i] = "[" + name + "] = { "
		for j, channel := range frame.Layout.List() {
			rows[i] += Format(".%s = %f, ", channel, m.Levels[i][j])
		}
		rows[i] += "}"
	}
	return start + "downmix type - " + m.Type.title() + "\n" + rows[0] + ",\n" + rows[1]
}

// SkipSamples tells how many samples at the start and at the end of the frame are not a part of the audio. A decoder gives this
// information only if the program wants to remove these samples itself.
type SkipSamples struct{ Start, End int }

// FrameDataName implements [FrameData].
func (SkipSamples) FrameDataName() string { return "Skip samples" }

// DependsOnChannels implements [FrameData].
func (SkipSamples) DependsOnChannels() bool { return false }

// Describe implements [FrameDescriber].
func (SkipSamples) Describe(*Frame, DescribeOptions) string {
	return "unknown side data type: 9, size 10 bytes" // FFmpeg shows only the size of this structure.
}

// RegionsOfInterest contains the parts of a picture that an encoder must compress with a different quality. If regions overlap, the
// first one applies.
type RegionsOfInterest struct{ Regions []RegionOfInterest }

// RegionOfInterest is one part of a picture.
type RegionOfInterest struct {
	Left, Top, Right, Bottom int      // The distances from the left and the top edge of the picture.
	Offset                   Rational // The change of the quantizer, from -1 for the best quality to 1 for the worst quality.
}

// FrameDataName implements [FrameData].
func (*RegionsOfInterest) FrameDataName() string { return "Regions Of Interest" }

// DependsOnChannels implements [FrameData].
func (*RegionsOfInterest) DependsOnChannels() bool { return false }

// DependsOnSize implements [SizeDependent].
func (*RegionsOfInterest) DependsOnSize() bool { return true }

// Describe implements [FrameDescriber].
func (r *RegionsOfInterest) Describe(*Frame, DescribeOptions) string {
	lines := make([]string, len(r.Regions))
	for i, v := range r.Regions {
		lines[i] = fmt.Sprintf("index: %d, region: (%d, %d) -> (%d, %d), qp offset: %s.", i, v.Left, v.Top, v.Right, v.Bottom, v.Offset)
	}
	return strings.Join(lines, "\n")
}
