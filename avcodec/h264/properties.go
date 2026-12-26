// Properties of the pictures of the H.264 decoder
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264_slice.c and h264_sei.c in FFmpeg 9.1.

package h264

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// setProperties sets the information about a complete picture for the user.
//
// Parameters:
//   - p: the picture.
func (d *decoder) setProperties(p *picture) {
	m := &d.messages
	m.useTiming(d.sps)
	hasStructure := d.sps.HasPictureTiming && m.timing != nil
	hasFields := d.structure != fullFrame || p.adaptive
	interlaced := hasFields
	if hasStructure {
		interlaced = false
		switch m.structure {
		case pictureTopField, pictureBottomField:
			interlaced = true
		case pictureTopBottom, pictureBottomTop:
			// Without fields in the stream, this can be a film with repeated fields.
			interlaced = hasFields || d.wasInterlaced
		}
		if m.clockTypes&3 != 0 && m.structure <= pictureBottomTop {
			interlaced = m.clockTypes&2 != 0
		}
	}
	d.wasInterlaced = interlaced

	topFirst := p.fieldOrders[0] < p.fieldOrders[1]
	if p.fieldOrders[0] == p.fieldOrders[1] {
		topFirst = interlaced
		if hasStructure {
			topFirst = m.structure == pictureTopBottom || m.structure == pictureTopBottomTop
		}
	}
	p.frame.ExtraFields = 0
	if hasStructure {
		switch m.structure {
		case pictureTopBottomTop, pictureBottomTopBottom:
			p.frame.ExtraFields = 1
		case pictureTwoTimes:
			p.frame.ExtraFields = 2
		case pictureThreeTimes:
			p.frame.ExtraFields = 4
		}
	}
	p.frame.Interlaced, p.frame.TopFieldFirst = interlaced, topFirst
	m.common.Attach(&p.frame)
	d.setTimecodes(&p.frame)
}

// setTimecodes adds the clock times of the fields to a frame.
//
// Parameters:
//   - f: the frame.
func (d *decoder) setTimecodes(f *avutil.Frame) {
	times, rate := d.messages.times, d.parameters.FrameRate
	if len(times) == 0 {
		return
	}
	codes := avcodec.FrameTimecodes{Count: len(times)}
	for i, t := range times {
		codes.Codes[i] = avutil.NewBinaryTimecode(rate, t.drops, t.hours, t.minutes, t.seconds, t.frame)
		f.Metadata.Set("timecode", codes.Codes[i].Text(rate))
	}
	f.SideData = append(f.SideData, codes)
	d.messages.times = nil
}
