// Chapters and timecodes in tracks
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

// Ported to Go from libavformat/mov.c and libavformat/dvdclut.c in FFmpeg 9.1.

package mov

import (
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf16"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the codes of tracks with timecodes.
var (
	timecodeTag = avformat.MakeTag("tmcd")
	cameraTag   = avformat.MakeTag("rtmd") // The metadata of Sony cameras.
)

// readChapters reads the tracks with chapters. A video track contains a picture for each chapter, and other tracks contain
// the titles.
func (d *demuxer) readChapters() {
	for _, id := range d.chapterTracks {
		t := d.withID(int(int32(id)))
		if t == nil {
			d.warn("Referenced QT chapter track not found")
			continue
		}
		if t.reader == nil {
			continue
		}
		start := t.reader.Tell()
		if t.stream.Type == avcodec.Video {
			d.readChapterPicture(t)
		} else {
			d.readChapterTitles(t)
		}
		t.reader.SeekTo(start)
	}
}

// readChapterPicture reads the first picture of a track. It is the picture of the first chapter.
//
// Parameters:
//   - t: the track.
func (d *demuxer) readChapterPicture(t *track) {
	s := t.stream
	s.Disposition |= avformat.DispositionAttachedPicture | avformat.DispositionTimedThumbnails
	if s.Picture != nil || len(s.Entries) == 0 {
		return
	}
	if t.reader.SeekTo(s.Entries[0].Position) != nil {
		d.warn("Failed to retrieve first frame")
		return
	}
	var picture avcodec.Packet
	if t.reader.ReadPacket(&picture, s.Entries[0].Size) == nil {
		s.SetPicture(picture.Data)
		s.Picture.Position, s.Picture.Corrupt = s.Entries[0].Position, picture.Corrupt
	}
}

// readChapterTitles reads the titles of the chapters from a track. The program then ignores the packets of the track.
//
// Parameters:
//   - t: the track.
func (d *demuxer) readChapterTitles(t *track) {
	s := t.stream
	s.Type, s.ID, s.Discard = avcodec.Data, avcodec.BinaryData, avcodec.DiscardAll
	for i, e := range s.Entries {
		end := s.Duration
		if i+1 < len(s.Entries) {
			end = s.Entries[i+1].Time
		}
		if end < e.Time {
			d.warn("ignoring stream duration which is shorter than chapters")
			end = avutil.NoTimestamp
		}
		if t.reader.SeekTo(e.Position) != nil {
			d.warn("Chapter %d not found in file", i)
			return
		}
		if size := int(t.reader.Big16()); size <= e.Size-2 {
			d.in.AddChapter(int64(i), s.TimeBase, e.Time, end, readTitle(t.reader, size))
		}
	}
}

// readTitle reads the title of a chapter. It has the encoding UTF-16 if it starts with a byte order mark, and UTF-8 if not.
//
// Parameters:
//   - r: the reader.
//   - size: the number of bytes.
func readTitle(r *avformat.Reader, size int) string {
	title := append([]byte(nil), r.Next(size)...)
	if len(title) < 2 {
		return cString(title)
	}
	var order binary.ByteOrder
	switch binary.BigEndian.Uint16(title) {
	case 0xFEFF:
		order = binary.BigEndian
	case 0xFFFE:
		order = binary.LittleEndian
	default:
		return cString(title)
	}
	var units []uint16
	for i := 2; i+1 < len(title); i += 2 {
		unit := order.Uint16(title[i:])
		if unit == 0 {
			break
		}
		units = append(units, unit)
	}
	return string(utf16.Decode(units))
}

// readTimecode reads the first sample of a track with timecodes. It contains the number of the first frame.
//
// Parameters:
//   - t: the track.
func (d *demuxer) readTimecode(t *track) {
	s := t.stream
	rate, frames := s.AverageRate, int64(t.timecodeFrames)
	if t.reader == nil || len(s.Entries) == 0 || rate.Num == 0 || rate.Den == 0 || frames == 0 {
		return
	}
	r := t.reader
	start := r.Tell()
	defer r.SeekTo(start)
	if r.SeekTo(s.Entries[0].Position) != nil {
		return
	}
	number := int64(r.Big32())

	const drops, wraps, negative = 1, 2, 4
	timecode, err := avutil.NewTimecode(rate, t.timecodeFlags&drops != 0)
	if err != nil {
		d.warn("%v", err)
		return
	}
	timecode.Wrap, timecode.Negative = t.timecodeFlags&wraps != 0, t.timecodeFlags&negative != 0
	if !timecode.Usual() {
		d.warn("Using non-standard frame rate %d/%d", rate.Num, rate.Den)
	}
	// The frame rate in the sample description can be half of the correct rate. Some files have a rate that is one too small,
	// because the program that made them did not round it correctly.
	rounded := (int64(rate.Num) + int64(rate.Den)/2) / int64(rate.Den)
	if frames == int64(rate.Num/rate.Den) && d.in.Strict < avutil.ComplianceStrict {
		frames = rounded
	}
	number = avutil.Rescale(number, rounded, frames, avutil.RoundNearest)
	s.Metadata.Set("timecode", timecode.Text(int(int32(number))))
}

// readCameraTimecode reads the timecode from the first sample of a track with the metadata of a camera.
//
// Parameters:
//   - t: the track.
func (d *demuxer) readCameraTimecode(t *track) {
	s, r := t.stream, t.reader
	if r == nil || len(s.Entries) == 0 {
		return
	}
	start := r.Tell()
	defer r.SeekTo(start)
	if r.SeekTo(s.Entries[0].Position) != nil {
		return
	}
	r.Skip(13)
	hours, minutes, seconds, drop, frames := r.Byte(), r.Byte(), r.Byte(), r.Byte(), r.Byte()
	separator := ':'
	if drop != 0 {
		separator = ';'
	}
	s.Metadata.Set("timecode", fmt.Sprintf("%02d:%02d:%02d%c%02d", hours, minutes, seconds, separator, frames))
}

// shareTimecodes copies each timecode to the tracks to which it applies. A timecode without such a track applies to the file.
func (d *demuxer) shareTimecodes() {
	var alone []string
	for _, t := range d.tracks {
		if t.stream.Tag != timecodeTag {
			continue
		}
		timecode, known := t.stream.Metadata.Get("timecode")
		used := false
		for _, other := range d.tracks {
			for _, id := range other.links("tmcd") {
				if int(int32(id)) != t.stream.Code {
					continue
				}
				used = true
				if _, found := other.stream.Metadata.Get("timecode"); known && !found {
					other.stream.Metadata.Set("timecode", timecode)
				}
			}
		}
		if known && !used {
			alone = append(alone, timecode)
		}
	}
	if len(alone) != 0 {
		d.in.Metadata.Set("timecode", alone[0])
	}
}

// dvdPaletteSize is the number of bytes in a palette with 16 colors.
const dvdPaletteSize = 16 * 4

// dvdPaletteText converts the palette of DVD subtitles to the text that the decoder reads.
//
// Parameters:
//   - palette: the colors. Each color has an empty byte, and the values Y, Cr and Cb.
func dvdPaletteText(palette []byte) []byte {
	const (
		bits = 10 // The number of fractional bits in the calculation.
		one  = 1 << bits
		half = one >> 1
	)
	// fixed converts a factor to an integer.
	fixed := func(factor float64) int { return int(float64(factor*one) + 0.5) }
	fullRange := func(factor float64) int { return fixed(float64(factor * 255.0 / 224.0)) }
	clip := func(v int) int { return min(max(v>>bits, 0), 255) }

	colors := make([]string, 0, 16)
	for color := palette; len(color) >= 4; color = color[4:] {
		y, cr, cb := (int(color[1])-16)*fixed(255.0/219.0), int(color[2])-128, int(color[3])-128
		red := fullRange(1.40200)*cr + half
		green := -fullRange(0.34414)*cb - fullRange(0.71414)*cr + half
		blue := fullRange(1.77200)*cb + half
		colors = append(colors, fmt.Sprintf("%06x", clip(y+red-one)<<16|clip(y+green-one)<<8|clip(y+blue-one)))
	}
	return []byte("palette: " + strings.Join(colors, ", ") + "\n")
}
