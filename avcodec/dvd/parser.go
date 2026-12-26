// The parsers for the subtitles and the navigation data of DVDs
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

// Ported to Go from libavcodec/dvdsub_parser.c and libavcodec/dvd_nav_parser.c in FFmpeg 9.1.

// Package dvd joins the parts of the subtitles and of the navigation data of DVDs.
package dvd

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

// navigation is the codec of the data for the menus and for the search.
const navigation avcodec.ID = "dvd_nav_packet"

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "dvdsub", Codecs: []avcodec.ID{avcodec.DVDSubtitle}, New: func() avcodec.FrameParser { return &subtitleParser{} },
	})
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "dvd_nav", Codecs: []avcodec.ID{navigation}, New: func() avcodec.FrameParser { return &navigationParser{} },
	})
}

// subtitleParser joins the packets that contain one picture.
type subtitleParser struct {
	picture []byte // The first part of a picture that is not complete.
	size    int    // The full size of this picture.
	ended   bool   // The caller got the picture, and the next packet starts a new one.
}

// Parse implements [avcodec.FrameParser].
func (s *subtitleParser) Parse(_ *avcodec.Parser, _ *avcodec.Parameters, data []byte) ([]byte, int) {
	if s.ended {
		s.picture, s.ended = s.picture[:0], false
	}
	if len(s.picture) == 0 {
		if len(data) < 2 {
			return data, len(data)
		}
		if s.size = int(binary.BigEndian.Uint16(data)); s.size == 0 { // Pictures of HD DVDs have a larger field.
			if len(data) < 6 {
				return data, len(data)
			}
			s.size = int(binary.BigEndian.Uint32(data[2:]))
			if s.size > math.MaxInt32-64 {
				return data, len(data)
			}
		}
	}
	if len(s.picture)+len(data) > s.size { // The size is not correct.
		s.picture = s.picture[:0]
		return nil, len(data)
	}
	s.picture = append(s.picture, data...)
	if len(s.picture) == s.size {
		s.ended = true
		return s.picture, len(data)
	}
	return nil, len(data)
}

// These are the sizes of the two parts of the navigation data.
const (
	presentationSize = 980
	searchSize       = 1018
)

// navigationParser joins the two parts of the navigation data.
type navigationParser struct {
	buffer  [presentationSize + searchSize]byte
	started bool // The buffer contains the first part.
}

// Parse implements [avcodec.FrameParser].
func (n *navigationParser) Parse(p *avcodec.Parser, _ *avcodec.Parameters, data []byte) ([]byte, int) {
	started := n.started
	n.started = false
	switch {
	case len(data) == presentationSize && data[0] == 0:
		start, end := binary.BigEndian.Uint32(data[0x0D:]), binary.BigEndian.Uint32(data[0x11:])
		if end > start {
			p.PTS, p.Duration = int64(start), int(end-start)
			copy(n.buffer[:], data)
			n.started = true
		}
	case started && len(data) == searchSize && data[0] == 1 && string(data[5:9]) == string(n.buffer[1:5]): // The same block of the disc.
		copy(n.buffer[presentationSize:], data)
		return n.buffer[:], len(data)
	}
	return nil, len(data)
}
