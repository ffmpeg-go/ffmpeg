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

// FrameData is information about a frame that only some codecs, filters and programs use. The types that implement it are
// small values that can be compared. A value never changes after it is on a frame.
type FrameData interface {
	// FrameDataName returns the name of the information, as FFmpeg shows it.
	FrameDataName() string
	// DependsOnChannels tells if the information is not valid after a change of the channel layout.
	DependsOnChannels() bool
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
	result := make(FrameDataList, 0, len(list)+1)
	for _, d := range list {
		if _, same := d.(T); !same {
			result = append(result, d)
		}
	}
	return append(result, value)
}

// WithoutChannels returns a list without the values that depend on the channel layout.
func (l FrameDataList) WithoutChannels() FrameDataList {
	var result FrameDataList
	for _, d := range l {
		if !d.DependsOnChannels() {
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

// SkipSamples tells how many samples at the start and at the end of the frame are not a part of the audio. A decoder gives this
// information only if the program wants to remove these samples itself.
type SkipSamples struct{ Start, End int }

// FrameDataName implements [FrameData].
func (SkipSamples) FrameDataName() string { return "Skip samples" }

// DependsOnChannels implements [FrameData].
func (SkipSamples) DependsOnChannels() bool { return false }
