// Segments for programs in the Motion JPEG decoder
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2003 Alex Beregszaszi
// Copyright (c) 2003-2004 Michael Niedermayer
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

// Ported to Go from libavcodec/mjpegdec.c in FFmpeg 9.1.

package mjpeg

import (
	"bytes"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/exif"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// readProgramData reads a segment for programs (APP0 to APP15). It ignores data that is not correct.
//
// Parameters:
//   - marker: the marker.
func (d *decoder) readProgramData(marker byte) {
	size, err := d.readSize()
	if err != nil {
		return
	}
	data := d.segment.Next(size)
	starts := func(name string, least int) bool {
		return len(data) >= len(name)+least && string(data[:len(name)]) == name
	}
	s := bitio.NewBytes(data)
	s.Skip(4)
	switch {
	case starts("AVI1", 0):
	case starts("JFIF", 0):
		if starts("JFIF", 8) {
			d.readJFIF(&s)
		}
	case starts("Adobe", 7) && !starts("Adobe_CM", 0):
		s.Skip(1 + 3*2)
		d.adobe = int(s.Byte())
	case starts("LJIF", 0):
		if starts("LJIF", 9) {
			s.Skip(4 * 2)
			d.setPegasus(s.Byte())
		}
	case starts("colr", 1):
	case starts("xfrm", 1):
		d.transform = int(s.Byte())
	case marker == markerJFIF+3 && starts("_JPS", 10):
		s.Skip(4 + 2 + 1)
		d.setStereo(s.Byte(), s.Byte(), s.Byte())
	case marker == markerAPP1 && starts("Exif", 2):
		s.Skip(2)
		if d.properties == nil {
			if properties, err := exif.Parse(s.Rest(), exif.TIFF); err == nil && len(properties.Entries) > 0 {
				d.properties = properties
			}
		}
	case marker == markerAPP2 && starts(profileName, 2):
		s.Skip(8)
		d.addProfile(int(s.Byte()), int(s.Byte()), s.Rest())
	case marker == markerAPP2 && starts(gainMapName, 5):
		if d.gainMap == nil {
			if g, err := avcodec.ParseGainMap(data[len(gainMapName):]); err == nil {
				d.gainMap = &g
			}
		}
	}
}

// readJFIF reads the usual segment of JPEG files.
//
// Parameters:
//   - s: the segment after its name.
func (d *decoder) readJFIF(s *bitio.Bytes) {
	s.Skip(1 + 2 + 1) // A zero, the version, and the unit.
	aspect := avutil.Rational{Num: int(s.Big16()), Den: int(s.Big16())}
	if aspect.Num == 0 || aspect.Den == 0 {
		aspect = avutil.Rational{Num: 0, Den: 1}
	}
	d.Stream.SampleAspect = aspect
	left := s.Left()
	width, height := int(s.Byte()), int(s.Byte())
	if thumbnail := width * height * 3; thumbnail > 0 && left-10-thumbnail > 0 {
		// As in FFmpeg, the decoder looks for the next marker in the thumbnail.
		d.segment.Skip(-thumbnail)
	}
}

// setPegasus sets the color transform for a lossless picture from an encoder of Pegasus.
//
// Parameters:
//   - mode: 1 for red, green and blue, and 2 for the reversible transform.
func (d *decoder) setPegasus(mode byte) {
	isRGB, pegasus := d.isRGB, d.pegasus
	if mode == 1 || mode == 2 {
		isRGB, pegasus = true, mode == 2
	}
	if d.isBayer || d.isOpen && (isRGB != d.isRGB || pegasus != d.pegasus) {
		return
	}
	d.isRGB, d.pegasus = isRGB, pegasus
}

// setStereo sets the position of two views in the picture.
//
// Parameters:
//   - flags: the bit 2 is not set if the first view is for the right eye.
//   - layout: the position.
//   - kind: 1 if there are two views.
func (d *decoder) setStereo(flags, layout, kind byte) {
	stereo := avcodec.Stereo3D{}
	if kind == 1 {
		switch layout {
		case 1:
			stereo.Type = avcodec.StereoLines
		case 2:
			stereo.Type = avcodec.StereoSideBySide
		case 3:
			stereo.Type = avcodec.StereoTopBottom
		}
		if flags&4 == 0 {
			stereo.Flags = 1
		}
	}
	d.stereo = &stereo
}

// addProfile adds one part of a color profile.
//
// Parameters:
//   - number: the number of the part. The first part has the number 1.
//   - count: the number of parts.
//   - data: the part.
func (d *decoder) addProfile(number, count int, data []byte) {
	if number == 0 || number > count || d.profile != nil && len(d.profile) != count {
		return
	}
	if d.profile == nil {
		d.profile = make([][]byte, count)
	}
	if d.profile[number-1] == nil {
		d.profile[number-1] = data
		d.profileParts++
	}
}

// addSideData adds the information from the segments to a frame.
//
// Parameters:
//   - f: the frame.
func (d *decoder) addSideData(f *avutil.Frame) {
	if d.stereo != nil {
		f.SideData = append(f.SideData, avcodec.FrameStereo3D{Stereo3D: *d.stereo})
	}
	if d.gainMap != nil {
		f.SideData = append(f.SideData, avcodec.FrameGainMap{GainMap: *d.gainMap})
	}
	if len(d.profile) > 0 && d.profileParts == len(d.profile) {
		f.SideData = append(f.SideData, avcodec.FrameICCProfile{Data: string(bytes.Join(d.profile, nil))})
	}
	if d.properties != nil {
		d.properties.AttachTo(f)
	}
}

// readComment reads a comment. Some encoders use it to give their name.
func (d *decoder) readComment() error {
	size, err := d.readSize()
	if err != nil || size == 0 {
		return err
	}
	data := d.segment.Next(size)
	text, _, _ := strings.Cut(strings.TrimSuffix(string(data), "\n"), "\x00")
	switch {
	case strings.HasPrefix(text, "AVID"):
		d.readAvid(data)
	case text == "CS=ITU601":
		d.isLimited = true
	case strings.HasPrefix(text, "Intel(R) JPEG Library, version 1") && d.Stream.Tag != 0,
		strings.HasPrefix(text, "Metasoft MJPEG Codec"):
		d.flipped = true
	case text == "MULTISCOPE II":
		d.Stream.SampleAspect = avutil.Rational{Num: 1, Den: 2}
		d.isMultiscope = true
	}
	return nil
}
