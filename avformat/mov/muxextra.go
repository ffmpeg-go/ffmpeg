// Tracks that the muxer of MP4 files makes
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/movenc.c in FFmpeg 9.1.

package mov

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// chapterStyle is the sample description of the track with the chapters.
var chapterStyle = []byte{
	0, 0, 0, 1, // The flags of the display.
	0, 0, // The position of the text.
	0, 0, 0, 0, // The color of the background.
	0, 0, 0, 0, 0, 0, 0, 0, // The box of the text.
	0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, // The characters with the style, the font, its style, its size and its color.
	0, 0, 0, 13, 'f', 't', 'a', 'b', 0, 1, 0, 1, 0, // One font without a name.
}

// makeChapterTrack makes the track for QuickTime with the names of the chapters.
func (m *muxer) makeChapterTrack() error {
	t := &outputTrack{
		mode: m.mode, tag: tagPlainText, scale: int64(m.scale), descriptions: [][]byte{chapterStyle},
		format: &avcodec.Parameters{Type: avcodec.Subtitle, Extradata: chapterStyle},
	}
	m.tracks, m.chapters = append(m.tracks, t), t
	base := avutil.Rational{Num: 1, Den: m.scale}
	for _, c := range m.out.Chapters {
		title, found := c.Metadata.Get("title")
		if !found {
			continue
		}
		start := avutil.RescaleTime(c.Start, c.TimeBase, base)
		p := &avcodec.Packet{PTS: start, DTS: start, Duration: avutil.RescaleTime(c.End, c.TimeBase, base) - start, Key: true}
		var b boxes
		b.u16(uint16(len(title)))
		b.text(title)
		b.box("encd", func() { b.numbers(0x100) }) // The text is in UTF-8.
		p.SetBuffer(nil, b)
		if err := m.addSample(t, p); err != nil {
			return err
		}
	}
	return nil
}

// timecodeOf returns the timecode of a video track from the metadata.
//
// Parameters:
//   - t: the track.
//
// The result is nil if there is no timecode, or if it is not correct.
func (m *muxer) timecodeOf(t *outputTrack) *avutil.Timecode {
	if t.stream.Type != avcodec.Video {
		return nil
	}
	text, found := m.out.Metadata.Get("timecode")
	if !found {
		if text, found = t.stream.Metadata.Get("timecode"); !found {
			return nil
		}
	}
	code, err := avutil.ParseTimecode(t.stream.AverageRate, text)
	if err != nil {
		m.warn("%v", err)
		return nil
	}
	return code
}

// countTimecodes counts the timecode tracks that the muxer makes. If the input has such a track, the muxer does not make one.
func (m *muxer) countTimecodes() error {
	if m.writeTimecodes == 0 || m.writeTimecodes < 0 && m.mode&(modeMP4|modeMOV) == 0 {
		return nil
	}
	exists := false
	for _, t := range m.tracks[:m.streams] {
		exists = exists || t.stream.Tag == tagTimecode
		if m.timecodeOf(t) != nil {
			m.timecodes++
		}
	}
	if exists && m.timecodes > 0 {
		m.warn("You requested a copy of the original timecode track so timecode metadata are now ignored")
		m.timecodes = 0
	}
	return nil
}

// makeTimecodeTracks makes a track with a timecode for each video track. The track has one sample with the first number.
func (m *muxer) makeTimecodeTracks() error {
	if m.timecodes == 0 {
		return nil
	}
	for _, source := range m.tracks[:m.streams] {
		code := m.timecodeOf(source)
		if code == nil {
			continue
		}
		frames := code.FramesPerSecond()
		t := &outputTrack{
			stream: source.stream, mode: m.mode, tag: tagTimecode, descriptions: [][]byte{nil}, sources: []*outputTrack{source},
			format: &avcodec.Parameters{Type: avcodec.Data, Tag: tagTimecode},
		}
		switch rate := source.stream.AverageRate; {
		case code.Drop:
			t.scale, t.flags = int64(frames)*1000, 1
		case rate.Den == 1001:
			t.scale = int64(rate.Num)
		default:
			t.scale = int64(frames)
		}
		m.tracks = append(m.tracks, t)
		frame := avutil.Rational{Num: source.stream.AverageRate.Den, Den: source.stream.AverageRate.Num}
		start := avutil.RescaleTime(int64(code.Start), frame, avutil.Rational{Num: 1, Den: int(t.scale)})
		p := &avcodec.Packet{PTS: start, DTS: start, Key: true}
		p.SetBuffer(nil, binary.BigEndian.AppendUint32(nil, uint32(code.Start)))
		if err := m.addSample(t, p); err != nil {
			return err
		}
	}
	return nil
}

// readDVDSubtitle reads the size of the video and the palette from the text in the extradata of a DVD subtitle.
//
// Parameters:
//   - data: the extradata.
func (t *outputTrack) readDVDSubtitle(data []byte) {
	const colors = 16
	width, height := 720, 480
	hasPalette, hasSize := false, false
	text, _, _ := strings.Cut(string(data), "\x00")
	for line := range strings.FieldsFuncSeq(text, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if list, found := strings.CutPrefix(line, "palette:"); found {
			palette := make([]byte, 0, 4*colors)
			for color := range strings.SplitSeq(list, ",") {
				value, err := strconv.ParseUint(strings.TrimSpace(color), 16, 24)
				if err != nil || len(palette) == cap(palette) {
					break
				}
				palette = binary.BigEndian.AppendUint32(palette, rgbToYUV(uint32(value)))
			}
			t.descriptions[t.description] = palette[:cap(palette)]
			hasPalette = true
		} else if size, found := strings.CutPrefix(line, "size:"); found {
			fmt.Sscanf(size, "%dx%d", &width, &height)
			hasSize = true
		}
		if hasPalette && hasSize {
			break
		}
	}
	t.format.Width, t.format.Height, t.height = width, height, height
}

// rgbToYUV converts a color to the format of DVD video.
//
// Parameters:
//   - rgb: the color with 8 bits for each component.
func rgbToYUV(rgb uint32) uint32 {
	r, g, b := int(rgb>>16&0xFF), int(rgb>>8&0xFF), int(rgb&0xFF)
	// The factors have the unit 1/1000. The results always have 8 bits.
	y := (16000 + 257*r + 504*g + 98*b) / 1000
	cb := (128000 - 148*r - 291*g + 439*b) / 1000
	cr := (128000 + 439*r - 368*g - 71*b) / 1000
	return uint32(y<<16 | cr<<8 | cb)
}
