// HDR metadata that changes during the video
// Copyright (c) 2018 Mohammad Izadi <moh.izadi at gmail.com>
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

// Ported to Go from libavutil/hdr_dynamic_metadata.c and libavutil/hdr_dynamic_metadata.h in FFmpeg 9.1.

package avcodec

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// HDR10Plus is the contents of [SideHDR10Plus]: how a display must change the brightness of a scene. The fields without a
// name are the unused bytes in the structure of FFmpeg.
type HDR10Plus struct {
	CountryCode uint8 // Files do not have this value.
	Version     uint8
	WindowCount uint8
	_           uint8
	Windows     [3]HDR10PlusWindow
	Target      PeakLuminance // The luminance of the display for which the values are correct.
	TargetPeak  PeakGrid
	SourcePeak  PeakGrid // The largest values of the display on which the video was made.
}

// PeakLuminance is a luminance in candelas for each square meter.
type PeakLuminance = SideRational

// PeakGrid contains the largest luminance in each part of a display.
type PeakGrid struct {
	Present       uint8 // 1 if the display has these values.
	Rows, Columns uint8
	_             uint8
	Values        [25][25]SideRational
}

// HDR10PlusWindow contains the values for one part of the picture.
type HDR10PlusWindow struct {
	Left, Top, Right, Bottom SideRational

	// These fields describe an ellipse in the window.
	CenterX, CenterY     uint16
	Angle                uint8
	_                    uint8
	InternalMajorAxis    uint16
	ExternalMajorAxis    uint16
	ExternalMinorAxis    uint16
	OverlapMode          int32
	LargestComponents    [3]SideRational // The largest value of each component in the scene.
	AverageLargest       SideRational    // The mean of the largest component of each pixel.
	PercentileCount      uint8
	_                    [3]uint8
	Percentiles          [15]HDR10PlusPercentile
	BrightPixels         SideRational
	HasToneMapping       uint8
	_                    [3]uint8
	KneeX, KneeY         SideRational
	AnchorCount          uint8
	_                    [3]uint8
	Anchors              [15]SideRational
	HasSaturationMapping uint8
	_                    [3]uint8
	SaturationWeight     SideRational
}

// HDR10PlusPercentile is the largest value of a part of the pixels.
type HDR10PlusPercentile struct {
	Percentage uint8
	_          [3]uint8
	Value      SideRational
}

// HDR2094App5 is the contents of [SideHDR2094App5]: the curves that adapt a picture to displays with a different headroom.
type HDR2094App5 struct {
	Version               uint8
	MinimumVersion        uint8
	HasReferenceWhite     uint8
	HasToneMapping        uint8
	ReferenceWhite        uint16
	Headroom              uint16
	UsesReferenceWhite    uint8
	AlternateCount        uint8
	ChromaticitiesMode    uint8
	HasCommonMix          uint8
	HasCommonCurve        uint8
	_                     uint8
	Chromaticities        [8]uint16
	AlternateHeadrooms    [4]uint16
	MixType               [4]uint8
	HasMixCoefficient     [4][6]uint8
	MixCoefficients       [4][6]uint16
	LastPoint             [4]uint8 // The number of points of each curve minus one.
	UsesCalculatedSlope   [4]uint8
	CurveX, CurveY, Theta [4][32]uint16
}

// metadataSyntax reads or writes the fields of the metadata. Thus one function describes the format for both directions.
type metadataSyntax struct {
	reader  bitio.Reader
	writer  bitio.Writer
	writing bool
	err     error
}

// fail records that the metadata is not correct.
func (s *metadataSyntax) fail() {
	if s.err == nil {
		s.err = fmt.Errorf("the dynamic HDR metadata is not correct: %w", avutil.ErrInvalidData)
	}
}

// field reads or writes a number.
//
// Parameters:
//   - s: the metadata.
//   - bits: the number of bits.
//   - values: the variables.
func field[T uint8 | uint16 | int32](s *metadataSyntax, bits int, values ...*T) {
	for _, v := range values {
		switch {
		case s.err != nil:
			return
		case s.writing:
			s.writer.Bits(bits, uint32(*v)&(1<<bits-1))
		case s.reader.Left() < bits:
			s.fail()
		default:
			*v = T(s.reader.Bits(bits))
		}
	}
}

// ratio reads or writes a fraction.
//
// Parameters:
//   - bits: the number of bits.
//   - den: the denominator of the numbers in the file.
//   - values: the variables.
func (s *metadataSyntax) ratio(bits int, den int32, values ...*SideRational) {
	for _, v := range values {
		var number int32
		if s.writing && v.Den != 0 {
			number = int32(int64(v.Num) * int64(den) / int64(v.Den))
		}
		field(s, bits, &number)
		if !s.writing {
			*v = SideRational{number, den}
		}
	}
}

// reserved reads or writes bits that must be zero.
//
// Parameters:
//   - bits: the number of bits.
func (s *metadataSyntax) reserved(bits int) {
	var zero uint8
	if field(s, bits, &zero); zero != 0 {
		s.fail()
	}
}

// grid reads or writes the luminance in the parts of a display.
//
// Parameters:
//   - g: the values.
func (s *metadataSyntax) grid(g *PeakGrid) {
	if field(s, 1, &g.Present); g.Present == 0 {
		return
	}
	field(s, 5, &g.Rows, &g.Columns)
	low := uint8(2)
	if s.writing {
		low = 0
	}
	if most := uint8(len(g.Values)); min(g.Rows, g.Columns) < low || max(g.Rows, g.Columns) > most {
		s.fail()
		return
	}
	for y := range g.Rows {
		for x := range g.Columns {
			s.ratio(4, 15, &g.Values[y][x])
		}
	}
}

// ellipse reads or writes the position of a window.
func (w *HDR10PlusWindow) ellipse(s *metadataSyntax) {
	s.ratio(16, 1, &w.Left, &w.Top, &w.Right, &w.Bottom)
	field(s, 16, &w.CenterX, &w.CenterY)
	field(s, 8, &w.Angle)
	field(s, 16, &w.InternalMajorAxis, &w.ExternalMajorAxis, &w.ExternalMinorAxis)
	field(s, 1, &w.OverlapMode)
}

// distribution reads or writes the brightness of the pixels in a window.
func (w *HDR10PlusWindow) distribution(s *metadataSyntax) {
	const unit = 100000
	s.ratio(17, unit, &w.LargestComponents[0], &w.LargestComponents[1], &w.LargestComponents[2], &w.AverageLargest)
	field(s, 4, &w.PercentileCount)
	for i := range min(int(w.PercentileCount), len(w.Percentiles)) {
		field(s, 7, &w.Percentiles[i].Percentage)
		s.ratio(17, unit, &w.Percentiles[i].Value)
	}
	s.ratio(10, 1000, &w.BrightPixels)
}

// mapping reads or writes the curve and the saturation of a window.
func (w *HDR10PlusWindow) mapping(s *metadataSyntax) {
	if field(s, 1, &w.HasToneMapping); w.HasToneMapping != 0 {
		s.ratio(12, 4095, &w.KneeX, &w.KneeY)
		field(s, 4, &w.AnchorCount)
		for i := range min(int(w.AnchorCount), len(w.Anchors)) {
			s.ratio(10, 1023, &w.Anchors[i])
		}
	}
	if field(s, 1, &w.HasSaturationMapping); w.HasSaturationMapping != 0 {
		s.ratio(6, 8, &w.SaturationWeight)
	}
}

// syntax reads or writes all fields.
func (h *HDR10Plus) syntax(s *metadataSyntax) {
	if s.writing {
		h.Version = 1
	}
	field(s, 8, &h.Version)
	field(s, 2, &h.WindowCount)
	if h.WindowCount > uint8(len(h.Windows)) || h.WindowCount == 0 && !s.writing {
		s.fail()
		return
	}
	windows := h.Windows[:h.WindowCount]
	for i := 1; i < len(windows); i++ {
		windows[i].ellipse(s) // The first window is the full picture.
	}
	s.ratio(27, 1, &h.Target)
	s.grid(&h.TargetPeak)
	for i := range windows {
		windows[i].distribution(s)
	}
	s.grid(&h.SourcePeak)
	for i := range windows {
		windows[i].mapping(s)
	}
}

// syntax reads or writes all fields.
func (h *HDR2094App5) syntax(s *metadataSyntax) {
	field(s, 3, &h.Version, &h.MinimumVersion)
	s.reserved(2)
	field(s, 1, &h.HasReferenceWhite, &h.HasToneMapping)
	s.reserved(6)
	if h.HasReferenceWhite != 0 {
		field(s, 16, &h.ReferenceWhite)
	}
	if h.HasToneMapping == 0 {
		return
	}
	field(s, 16, &h.Headroom)
	if field(s, 1, &h.UsesReferenceWhite); h.UsesReferenceWhite != 0 {
		s.reserved(7)
		return
	}
	if field(s, 3, &h.AlternateCount); int(h.AlternateCount) > len(h.AlternateHeadrooms) {
		s.fail()
		return
	}
	field(s, 2, &h.ChromaticitiesMode)
	field(s, 1, &h.HasCommonMix, &h.HasCommonCurve)
	if h.ChromaticitiesMode == 3 {
		for i := range h.Chromaticities {
			field(s, 16, &h.Chromaticities[i])
		}
	}
	for i := range int(h.AlternateCount) {
		field(s, 16, &h.AlternateHeadrooms[i])
		h.mix(s, i)
		h.curve(s, i)
	}
}

// mix reads or writes how the components of a pixel select the gain.
//
// Parameters:
//   - s: the metadata.
//   - i: the number of the alternate picture.
func (h *HDR2094App5) mix(s *metadataSyntax, i int) {
	const custom = 3 // The type with coefficients.
	if i > 0 && h.HasCommonMix != 0 {
		if h.MixType[i] = h.MixType[0]; h.MixType[i] == custom {
			h.HasMixCoefficient[i], h.MixCoefficients[i] = h.HasMixCoefficient[0], h.MixCoefficients[0]
		}
		return
	}
	if field(s, 2, &h.MixType[i]); h.MixType[i] != custom {
		s.reserved(6)
		return
	}
	for k := range h.HasMixCoefficient[i] {
		field(s, 1, &h.HasMixCoefficient[i][k])
	}
	for k, present := range h.HasMixCoefficient[i] {
		if present != 0 {
			field(s, 16, &h.MixCoefficients[i][k])
		}
	}
}

// curve reads or writes the curve of an alternate picture.
//
// Parameters:
//   - s: the metadata.
//   - i: the number of the alternate picture.
func (h *HDR2094App5) curve(s *metadataSyntax, i int) {
	points := func(values *[32]uint16) {
		for c := range int(min(h.LastPoint[i], 31)) + 1 {
			field(s, 16, &values[c])
		}
	}
	if i == 0 || h.HasCommonCurve == 0 {
		field(s, 5, &h.LastPoint[i])
		field(s, 1, &h.UsesCalculatedSlope[i])
		s.reserved(2)
		points(&h.CurveX[i])
	} else {
		h.LastPoint[i], h.UsesCalculatedSlope[i], h.CurveX[i] = h.LastPoint[0], h.UsesCalculatedSlope[0], h.CurveX[0]
	}
	points(&h.CurveY[i])
	if h.UsesCalculatedSlope[i] == 0 {
		points(&h.Theta[i])
	}
}

// largestHDR10Plus is the largest number of bytes of [HDR10Plus] in a file.
const largestHDR10Plus = 907

// ParseHDR10Plus reads the metadata from a message in the format ITU-T T.35.
//
// Parameters:
//   - data: the message after the codes that identify it.
func ParseHDR10Plus(data []byte) (*HDR10Plus, error) {
	if len(data) > largestHDR10Plus {
		return nil, fmt.Errorf("the HDR10+ metadata is too large: %w", avutil.ErrInvalidData)
	}
	h, s := new(HDR10Plus), metadataSyntax{reader: bitio.NewReader(data)}
	h.syntax(&s)
	return h, s.err
}

// Pack returns a message in the format ITU-T T.35 without the codes that identify it.
func (h HDR10Plus) Pack() ([]byte, error) {
	s := metadataSyntax{writing: true}
	h.syntax(&s)
	return s.writer.Bytes(), s.err
}

// ParseHDR2094App5 reads the metadata from a message in the format ITU-T T.35.
//
// Parameters:
//   - data: the message after the codes that identify it.
func ParseHDR2094App5(data []byte) (*HDR2094App5, error) {
	h, s := new(HDR2094App5), metadataSyntax{reader: bitio.NewReader(data)}
	h.syntax(&s)
	return h, s.err
}

// Pack returns a message in the format ITU-T T.35 without the codes that identify it.
func (h HDR2094App5) Pack() ([]byte, error) {
	s := metadataSyntax{writing: true}
	if h.Version >= 8 || h.MinimumVersion >= 3 {
		s.fail()
	}
	h.syntax(&s)
	return s.writer.Bytes(), s.err
}
