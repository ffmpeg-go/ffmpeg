// Information about frames that video decoders find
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

// Ported to Go from libavutil/side_data.c in FFmpeg 9.1.

package avcodec

import "github.com/avsuite-go/ffmpeg/avutil"

// frameProperty is the part that is common to the information about a frame that does not depend on the audio channels.
type frameProperty struct{}

// DependsOnChannels implements [avutil.FrameData].
func (frameProperty) DependsOnChannels() bool { return false }

// colorProperty is a [frameProperty] that is about the colors.
type colorProperty struct{ frameProperty }

// DependsOnColor implements [avutil.ColorDependent].
func (colorProperty) DependsOnColor() bool { return true }

// These types are the information in [avutil.Frame.SideData] that video decoders find.
type (
	// FrameStereo3D tells how a frame contains two views.
	FrameStereo3D struct {
		frameProperty
		Stereo3D
	}
	// FrameDisplayMatrix tells how a device must rotate a frame.
	FrameDisplayMatrix struct {
		frameProperty
		DisplayMatrix
	}
	// FrameAmbientViewing is the light around the display.
	FrameAmbientViewing struct {
		frameProperty
		AmbientViewing
	}
	// FrameMasteringDisplay is the display on which the maker of the stream examined the colors.
	FrameMasteringDisplay struct {
		colorProperty
		MasteringDisplay
	}
	// FrameContentLight is the largest luminance.
	FrameContentLight struct {
		colorProperty
		ContentLight
	}
	// FrameActiveFormat tells which part of the frame contains the picture. Refer to ETSI TS 101 154.
	FrameActiveFormat struct {
		frameProperty
		Format uint8
	}
	// FrameCaptions contains the closed captions of ATSC A/53. Each caption has three bytes.
	FrameCaptions struct {
		frameProperty
		Data string
	}
	// FrameUserData is a message for which only its sender knows the syntax. The first 16 bytes identify the sender. A
	// frame can have many of them.
	FrameUserData struct {
		frameProperty
		Data string
	}
	// FrameEnhancement contains the data of an LCEVC enhancement layer.
	FrameEnhancement struct {
		frameProperty
		Data string
	}
	// FrameTimecodes contains the clock times of the fields of a frame.
	FrameTimecodes struct {
		frameProperty
		Count int
		Codes [3]avutil.BinaryTimecode
	}
	// FramePanScan tells which part of the frame a device with a different shape must show.
	FramePanScan struct {
		frameProperty
		ID            int32
		Width, Height int32       // The size of the part. The unit is 1/16 pixel.
		Positions     [3][2]int16 // The position of the center for each field. The unit is 1/16 pixel.
	}
	// FrameGroupTimecode is the time in the header of a group of pictures in MPEG-1 and MPEG-2 video.
	FrameGroupTimecode struct {
		frameProperty
		Code int64
	}
	// FrameICCProfile contains the description of the colors in the format of the International Color Consortium.
	FrameICCProfile struct {
		frameProperty
		Name string // It is empty if it is not known.
		Data string
	}
	// FrameGainMap tells how to change a picture for a display that is brighter or darker.
	FrameGainMap struct {
		frameProperty
		GainMap
	}
	// FrameRawColor tells how to make colors from the samples of a camera sensor.
	FrameRawColor struct {
		frameProperty
		Black, White avutil.Rational // The smallest and the largest sample. The range of the numbers is from 0 to 1.
		Temperature  int             // The color temperature of the white balance, in kelvins.
		// Red and Blue are the factors for these samples before the calculation of the missing colors.
		Red, Blue avutil.Rational
		// Matrix makes linear CIE XYZ values from the colors of the camera, and Gain is the factor for the result. They are zero if
		// the file does not have them.
		Matrix [3][3]avutil.Rational
		Gain   avutil.Rational
	}
	// FrameEXIF contains the properties that a camera adds to a picture, with the header of a TIFF file.
	FrameEXIF struct {
		frameProperty
		Data string
	}
)

// FrameDataName implements [avutil.FrameData].
func (FrameRawColor) FrameDataName() string { return "RAW camera color parameters" }

// FrameDataName implements [avutil.FrameData].
func (FrameStereo3D) FrameDataName() string { return "Stereo 3D" }

// FrameDataName implements [avutil.FrameData].
func (FrameDisplayMatrix) FrameDataName() string { return "3x3 displaymatrix" }

// FrameDataName implements [avutil.FrameData].
func (FrameAmbientViewing) FrameDataName() string { return "Ambient viewing environment" }

// FrameDataName implements [avutil.FrameData].
func (FrameMasteringDisplay) FrameDataName() string { return "Mastering display metadata" }

// FrameDataName implements [avutil.FrameData].
func (FrameContentLight) FrameDataName() string { return "Content light level metadata" }

// FrameDataName implements [avutil.FrameData].
func (FrameActiveFormat) FrameDataName() string { return "Active format description" }

// FrameDataName implements [avutil.FrameData].
func (FrameCaptions) FrameDataName() string { return "ATSC A53 Part 4 Closed Captions" }

// FrameDataName implements [avutil.FrameData].
func (FrameUserData) FrameDataName() string { return "H.26[45] User Data Unregistered SEI message" }

// FrameDataName implements [avutil.FrameData].
func (FrameEnhancement) FrameDataName() string { return "LCEVC NAL data" }

// FrameDataName implements [avutil.FrameData].
func (FrameTimecodes) FrameDataName() string { return "SMPTE 12-1 timecode" }

// FrameDataName implements [avutil.FrameData].
func (FramePanScan) FrameDataName() string { return "AVPanScan" }

// FrameDataName implements [avutil.FrameData].
func (FrameGroupTimecode) FrameDataName() string { return "GOP timecode" }

// FrameDataName implements [avutil.FrameData].
func (FrameICCProfile) FrameDataName() string { return "ICC profile" }

// FrameDataName implements [avutil.FrameData].
func (FrameGainMap) FrameDataName() string { return "Gain map parameters" }

// FrameDataName implements [avutil.FrameData].
func (FrameEXIF) FrameDataName() string { return "EXIF metadata" }
