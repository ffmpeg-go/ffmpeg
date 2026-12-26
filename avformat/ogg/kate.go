// Kate and OggSpots in Ogg files
// Copyright (C) 2001-2007 VLC authors and VideoLAN
// Copyright (C) 2008 Vincent Penquerc'h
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

// Ported to Go from modules/demux/ogg.c, modules/demux/xiph_metadata.h and modules/codec/oggspots.c in VLC 4.0 (development
// version).

package ogg

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/xiph"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/language"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	codecs = append(codecs,
		&codec{magic: "\x80kate\x00\x00\x00", headers: 2, timeAtStart: true, new: func(o *logical) mapping { return &kate{sparse: sparse{base: base{o}}} }},
		&codec{magic: "SPOTS\x00\x00\x00", headers: 1, timeAtStart: true, new: func(o *logical) mapping { return &spots{sparse{base: base{o}}} }},
	)
}

// sparse is a stream with packets that come at irregular times. The time of a page is that of its last packet. It has two
// parts: the time of an earlier packet in the high bits, and the time after it in the low bits.
type sparse struct {
	base
	shift int // The number of the low bits.
}

// times implements mapping.
func (s *sparse) times(granule uint64) (uint64, int64) {
	time := granule>>s.shift + granule&(1<<s.shift-1)
	return time, int64(time)
}

// setRate sets the unit of the times.
//
// Parameters:
//   - num, den: the number of units in one second.
//   - shift: refer to [sparse].
func (s *sparse) setRate(num, den uint64, shift byte) error {
	const most = 1<<31 - 1
	if num == 0 || den == 0 || num > most || den > most || shift >= 64 {
		return invalid("the unit of the times")
	}
	s.shift = int(shift)
	s.o.SetTimeBase(64, int64(den), int64(num))
	return nil
}

// These are the types of the Kate packets.
const (
	kateHeader = 0x80 // All headers have this bit.
	kateText   = 0x00
	kateRepeat = 0x02 // A copy of an earlier event, for a player that starts here.
)

// kateCategories gives the titles for the types of the streams.
var kateCategories = map[string]string{
	"CC": "Closed captions", "SUB": "Subtitles", "TAD": "Textual audio descriptions", "KTV": "Karaoke", "TIK": "Ticker text",
	"AR": "Active regions", "NB": "Semantic annotations", "META": "Metadata", "TRX": "Transcript", "LRC": "Lyrics",
	"LIN": "Linguistic markup", "CUE": "Cue points", "subtitles": "Subtitles", "spu-subtitles": "Subtitles (images)",
	"lyrics": "Lyrics", "K-SPU": "Subtitles (images)", "K-SLD-T": "Slides (text)", "K-SLD-I": "Slides (images)",
}

// kate is the format of Kate streams, which contain subtitles.
type kate struct {
	sparse
	headers [][]byte
	count   int // The number of headers.
}

// header implements mapping.
func (k *kate) header(packet []byte) (bool, error) {
	const (
		commentsType  = 0x81
		commentsStart = 9
		mostHeaders   = 256
	)
	if len(packet) == 0 || packet[0]&kateHeader == 0 || len(k.headers) == mostHeaders {
		return false, nil
	}
	switch packet[0] {
	case kateHeader:
		if len(k.headers) > 0 {
			return false, invalid("the number of the Kate headers")
		}
		if err := k.readFormat(packet); err != nil {
			return false, err
		}
	case commentsType:
		if len(packet) > commentsStart {
			_ = k.readComments(packet[commentsStart:]) // Damaged metadata does not stop the program.
		}
	}
	k.headers = append(k.headers, bytes.Clone(packet))
	k.o.Extradata = xiph.JoinLaced(k.headers)
	return true, nil
}

// readFormat reads the first header.
//
// Parameters:
//   - packet: the header.
func (k *kate) readFormat(packet []byte) error {
	const (
		size        = 64
		stringSize  = 16
		versionAt   = 9
		shiftAt     = 15
		rateAt      = 24
		languageAt  = 32
		categoryAt  = languageAt + stringSize
		lastVersion = 0
	)
	if len(packet) < size {
		return invalid("the size of the Kate header")
	}
	if version := packet[versionAt]; version > lastVersion {
		return fmt.Errorf("version %d of Kate: %w", version, avutil.ErrUnsupported)
	}
	number := func(at int) uint64 { return uint64(binary.LittleEndian.Uint32(packet[at:])) }
	if err := k.setRate(number(rateAt), number(rateAt+4), packet[shiftAt]); err != nil {
		return err
	}
	s := k.o
	s.Type, s.ID = avcodec.Subtitle, "kate"
	text := func(at int) string {
		name, _, _ := bytes.Cut(packet[at:at+stringSize], []byte{0})
		return string(name)
	}
	if name := text(languageAt); name != "" {
		words := strings.FieldsFunc(name, func(c rune) bool { return c == '-' || c == '_' }) // The second word is the country.
		if code := language.Convert(strings.Join(words[:min(len(words), 1)], ""), language.Bibliographic); code != "" {
			name = code
		}
		s.Metadata.Set("language", name)
	}
	if title := kateCategories[text(categoryAt)]; title != "" {
		s.Metadata.Set("title", title)
	}
	return nil
}

// data implements mapping.
func (k *kate) data(packet []byte) (bool, error) {
	const (
		startAt    = 1
		durationAt = startAt + 8
		leastSize  = durationAt + 8
	)
	if len(packet) < leastSize || packet[0] != kateText && packet[0] != kateRepeat {
		return true, nil // The packet has no text. It only shows that the stream continues, or that it ends.
	}
	number := func(at int) int64 { return int64(binary.LittleEndian.Uint64(packet[at:])) }
	start, duration := number(startAt), number(durationAt)
	const most = 1 << 62
	if start < 0 || duration < 0 || start >= most || duration >= most {
		return false, invalid("the time of a Kate packet")
	}
	o := k.o
	now := start
	if packet[0] == kateRepeat && o.endsPage && o.granule != noGranule {
		// The time of the page is that of the copy.
		if _, time := k.times(o.granule); time > start {
			now = time
		}
	}
	o.pts, o.dts, o.key = now, now, true
	o.duration = max(start+duration-now, 0)
	return false, nil
}

// spots is the format of OggSpots streams, which contain a picture for each part of an audio stream. The demuxer removes the
// header of each packet. Thus the stream contains usual PNG or JPEG pictures.
type spots struct{ sparse }

// spotsFormat returns the codec for the name of a format. It is empty if the format is not known.
//
// Parameters:
//   - name: the 8 bytes of the name.
func spotsFormat(name []byte) avcodec.ID {
	switch {
	case bytes.HasPrefix(name, []byte("PNG")):
		return avcodec.PNG
	case bytes.HasPrefix(name, []byte("JPEG")):
		return avcodec.MJPEG
	}
	return ""
}

// header implements mapping.
func (m *spots) header(packet []byte) (bool, error) {
	const (
		size      = 52
		versionAt = 8
		rateAt    = 12
		shiftAt   = 28
		formatAt  = 32
		sizeAt    = 40
	)
	s := m.o
	if s.headers > 0 {
		return false, nil
	}
	if len(packet) != size {
		return false, invalid("the size of the OggSpots header")
	}
	le := binary.LittleEndian
	if major, minor := le.Uint16(packet[versionAt:]), le.Uint16(packet[versionAt+2:]); major != 0 || minor != 1 {
		return false, fmt.Errorf("version %d.%d of OggSpots: %w", major, minor, avutil.ErrUnsupported)
	}
	num, den := le.Uint64(packet[rateAt:]), le.Uint64(packet[rateAt+8:])
	if num == 1 && den == 30 {
		num, den = den, num // The specification had an error, and some programs obey it.
	}
	if err := m.setRate(num, den, packet[shiftAt]); err != nil {
		return false, err
	}
	s.Type, s.ID = avcodec.Video, spotsFormat(packet[formatAt:])
	s.Width, s.Height = int(le.Uint16(packet[sizeAt:])), int(le.Uint16(packet[sizeAt+2:]))
	s.Aspect = avutil.Rational{Num: 1, Den: 1}
	s.Parsing = avformat.ParseNone
	return true, nil
}

// times implements mapping. VLC uses only the high bits of the time.
func (m *spots) times(granule uint64) (uint64, int64) {
	time := granule >> m.shift
	return time, int64(time)
}

// data implements mapping.
func (m *spots) data(packet []byte) (bool, error) {
	const leastHeader = 20
	o := m.o
	if len(packet) < leastHeader {
		return true, nil
	}
	size := binary.LittleEndian.Uint32(packet)
	if size < leastHeader || uint64(size) > uint64(len(packet)) || spotsFormat(packet[4:]) != o.ID {
		o.d.in.Warn("a packet of the OggSpots stream is not correct")
		return true, nil
	}
	o.key = true
	o.start, o.size = o.start+int(size), o.size-int(size)
	return false, nil
}
