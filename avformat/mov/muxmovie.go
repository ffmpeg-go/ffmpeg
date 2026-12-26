// Header of MP4 files for the output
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
	"errors"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// writeMovie writes the header at the present position of the file.
func (m *muxer) writeMovie() error {
	m.moviePosition = m.out.Writer.Tell()
	movie, err := m.movie()
	if err == nil {
		m.out.Writer.Write(movie)
	}
	return err
}

// placeMovie makes the header for a file in which the data of the packets starts immediately after it. For this, the function
// adds the size of the header to the offsets of the tracks.
func (m *muxer) placeMovie() ([]byte, error) {
	size := 0
	// The size of the header can change if the new positions need more bits.
	for {
		movie, err := m.movie()
		if err != nil || len(movie) == size {
			return movie, err
		}
		for _, t := range m.tracks {
			t.offset += int64(len(movie) - size)
		}
		size = len(movie)
	}
}

// movie makes the header of the file, which describes all tracks.
func (m *muxer) movie() (b boxes, err error) {
	m.numberTracks()
	for _, t := range m.tracks {
		if len(t.samples) > 0 {
			t.makeChunks()
		}
	}
	m.referTracks()
	b.box("moov", func() {
		m.movieHeader(&b)
		if m.mode&(modeMOV|modeAVIF) == 0 && !m.omitProfiles {
			m.profileBox(&b)
		}
		for i, t := range m.tracks {
			if len(t.samples) > 0 || m.has(fragmented) || m.mode == modeAVIF {
				stream := t.stream
				if i >= m.streams {
					stream = nil
				}
				if err = m.trackBox(&b, t, stream); err != nil {
					return
				}
			}
		}
		if m.has(fragmented) && !m.isFinal() {
			b.box("mvex", func() {
				for _, t := range m.tracks {
					// The defaults are the first sample description, and zero for the other values.
					b.fullBox("trex", 0, 0, func() { b.numbers(t.id, 1, 0, 0, 0) })
				}
			})
		}
		switch m.mode {
		case modePSP:
			m.portableTitle(&b)
		case modeAVIF:
		default:
			m.userData(&b)
		}
		for _, t := range m.tracks[:m.streams] {
			t.protectionHeaders(&b)
		}
	})
	return b, err
}

// isFinal tells if the header is the second one, which replaces all fragments.
func (m *muxer) isFinal() bool { return m.has(hybridFragments) && m.hasMovie }

// numberTracks gives a number to each track that is in the file.
func (m *muxer) numberTracks() {
	if m.numbered {
		return
	}
	m.numbered = true
	next := uint32(0)
	if m.streamIDs {
		for _, t := range m.tracks[:m.streams] {
			next = max(next, uint32(t.stream.Code))
		}
	}
	for i, t := range m.tracks {
		if len(t.samples) == 0 && !m.has(fragmented) {
			continue
		}
		if m.streamIDs && i < m.streams {
			t.id = uint32(t.stream.Code)
			continue
		}
		if !m.streamIDs {
			index := i
			if t.stream != nil {
				index = t.stream.Index
			}
			next = max(next, uint32(index))
		}
		next++
		t.id = next
	}
}

// makeChunks puts samples that are together in the file into chunks.
func (t *outputTrack) makeChunks() {
	const largest = 1 << 20
	first := &t.samples[0]
	first.chunk = 1
	if t.chunks != 0 {
		return
	}
	t.chunks = 1
	size := int64(first.size)
	for i := range t.samples[1:] {
		s := &t.samples[1+i]
		if first.position+size == s.position && first.description == s.description && size+int64(s.size) < largest {
			size += int64(s.size)
			first.inChunk += s.entries
			continue
		}
		s.chunk = first.chunk + 1
		first, size = s, int64(s.size)
		t.chunks++
	}
}

// referTracks adds the references between the tracks.
func (m *muxer) referTracks() {
	if m.chapters != nil {
		for _, t := range m.tracks[:m.streams] {
			t.refer("chap", m.chapters.id)
		}
	}
	for _, t := range m.tracks {
		if tagText(t.tag) == "lvc1" && len(t.sources) > 0 {
			t.refer("sbas", t.sources[0].id)
			continue
		}
		if t.stream != nil && t.stream.Type == avcodec.Audio {
			data := t.stream.SideData.Get(avcodec.SideFallbackTrack)
			if other, ok := avcodec.UnpackSideData[int32](data); ok && other >= 0 && int(other) < len(m.tracks) {
				t.refer("fall", m.tracks[other].id)
			}
		}
		for _, source := range t.sources {
			source.refer(tagText(t.tag), t.id)
		}
		if m.timecodes > 0 && len(t.sources) > 0 {
			t.duration = avutil.Rescale(t.sources[0].duration, t.scale, t.sources[0].scale, avutil.RoundNearest)
		}
	}
}

// ptsRange returns the first and the last presentation time of a track.
//
// Parameters:
//   - last: the last presentation time, or the same without the packets that a player does not show.
//
// The result starts at zero if the times are not known.
func (t *outputTrack) ptsRange(last int64) (start, end int64) {
	if t.start == avutil.NoTimestamp || t.first == avutil.NoTimestamp || t.end == avutil.NoTimestamp {
		return 0, t.duration
	}
	return t.start + t.first, last
}

// source returns the track that gives the times of a track. A track with timecodes, which the muxer makes, has the times of
// its video.
//
// Parameters:
//   - t: the track.
func (m *muxer) source(t *outputTrack) *outputTrack {
	if t.tag == tagTimecode && m.timecodes > 0 && len(t.sources) > 0 {
		return m.source(t.sources[0])
	}
	return t
}

// movieTime converts a time of a track to the time units of the movie. It rounds up.
//
// Parameters:
//   - t: the track.
//   - time: the time.
func (m *muxer) movieTime(t *outputTrack, time int64) int64 {
	return avutil.Rescale(time, int64(m.scale), t.scale, avutil.RoundUp)
}

// durations returns the duration of the samples in the units of the track, and the durations with the edit list in the units
// of the movie.
//
// Parameters:
//   - t: the track.
//
// The value shown is the duration for a player. The value edit is the duration in the edit list.
func (m *muxer) durations(t *outputTrack) (samples, shown, edit int64) {
	from := m.source(t)
	convert := func(v int64) int64 { return v }
	if from != t {
		convert = func(v int64) int64 { return avutil.Rescale(v, t.scale, from.scale, avutil.RoundNearest) }
	}
	start, end := from.ptsRange(from.end)
	if start, end = convert(start), convert(end); m.useEdits != 0 {
		start = 0 // The edit list removes negative times, and adds a delay if the track starts later.
	}
	editStart, editEnd := from.ptsRange(from.editEnd)
	return convert(from.duration), m.movieTime(t, end-start), m.movieTime(t, convert(editEnd)-convert(editStart))
}

// timeVersion returns the version of a box with a duration. The version 1 has more bits.
//
// Parameters:
//   - t: the track, or nil.
//   - duration: the duration.
func timeVersion(t *outputTrack, duration int64) byte {
	if duration < math.MaxInt32 && (t == nil || t.mode != modeISM) {
		return 0
	}
	return 1
}

// matrix writes the matrix for the position of the video.
//
// Parameters:
//   - values: the matrix.
func (b *boxes) matrix(values avcodec.DisplayMatrix) {
	for _, v := range values {
		b.u32(uint32(v))
	}
}

// identityMatrix does not change the position of the video.
var identityMatrix = avcodec.DisplayMatrix{0: 1 << 16, 4: 1 << 16, 8: 1 << 30}

// movieHeader writes the box with the duration of the movie.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (m *muxer) movieHeader(b *boxes) {
	last, duration := uint32(1), int64(0)
	for _, t := range m.tracks {
		if len(t.samples) > 0 && t.scale != 0 && !m.has(emptyMovie) {
			_, shown, _ := m.durations(t)
			duration, last = max(duration, shown), max(last, t.id)
		}
	}
	version := timeVersion(nil, duration)
	b.fullBox("mvhd", version, 0, func() {
		b.time(version, int64(m.time))
		b.time(version, int64(m.time))
		b.u32(uint32(m.scale))
		b.time(version, duration)
		b.u32(1 << 16)   // The usual speed.
		b.u16(1 << 8)    // The usual volume.
		b.zeros(2 + 2*4) // These bytes have no function.
		b.matrix(identityMatrix)
		b.zeros(6 * 4) // The times of the preview, the poster and the selection.
		b.u32(last + 1)
	})
}

// profileBox writes the box with the profiles of the audio and the video.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (m *muxer) profileBox(b *boxes) {
	// profile returns a profile, or a value that tells if the file has tracks of a type.
	profile := func(selected int, kind avcodec.MediaType) byte {
		const none, unknown = 0xFF, 0xFE
		if selected >= 0 {
			return byte(selected)
		}
		if slices.ContainsFunc(m.tracks, func(t *outputTrack) bool {
			return t.format.Type == kind && (len(t.samples) > 0 || m.has(emptyMovie))
		}) {
			return unknown
		}
		return none
	}
	b.fullBox("iods", 0, 0, func() {
		b.descriptor(0x10, 7)
		b.u16(0x4F)
		b.bytes([]byte{0xFF, 0xFF, profile(m.audioProfile, avcodec.Audio), profile(m.videoProfile, avcodec.Video), 0xFF})
	})
}

// trackBox writes the box that describes a track.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
//   - s: its stream, or nil if the muxer makes the track.
func (m *muxer) trackBox(b *boxes, t *outputTrack, s *avformat.Stream) (err error) {
	if m.has(emptyMovie) {
		// The muxer can already have samples, but they belong to a fragment.
		samples, chunks := t.samples, t.chunks
		t.samples, t.chunks = nil, 0
		defer func() { t.samples, t.chunks = samples, chunks }()
	}
	b.box("trak", func() {
		m.trackHeader(b, t, s)
		if t.start != avutil.NoTimestamp {
			if m.useEdits != 0 {
				m.editBox(b, t)
			} else if len(t.samples) > 0 && t.samples[0].dts != 0 || t.mode == modePSP || t.isCaption() {
				m.warn("Not writing any edit list even though one would have been required")
			}
		}
		if m.pictures.animated {
			m.editBox(b, t)
		}
		if len(t.references) > 0 {
			b.box("tref", func() {
				for _, r := range t.references {
					b.box(r.name, func() { b.numbers(r.tracks...) })
				}
			})
		}
		if err = m.mediaBox(b, t); err != nil {
			return
		}
		if t.mode == modePSP {
			// The device plays the file only if this box is here. The meaning of the values is not known.
			b.box("uuid", func() {
				b.text("USMT")
				b.numbers(0x21D24FCE, 0xBB88695C, 0xFAC9C740, 0x1C)
				b.text("MTDT")
				b.numbers(0x00010012, 0x0A, 0x55C40000, 1, 0)
			})
		}
		if t.mode == modeMOV && s != nil && s.Aspect.Num != 0 &&
			(t.format.Type == avcodec.Video && s.Aspect.Num != s.Aspect.Den || t.isCaption()) {
			t.apertureBox(b)
		}
		m.trackMetadata(b, s)
	})
	return err
}

// groupTypes contains the types of the tracks. The index is the number of the alternate group. A player uses only one track of
// each group.
var groupTypes = []avcodec.MediaType{avcodec.Video, avcodec.Audio, avcodec.Data, avcodec.Subtitle}

// trackHeader writes the box with the general properties of a track.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
//   - s: its stream, or nil if the muxer makes the track.
func (m *muxer) trackHeader(b *boxes, t *outputTrack, s *avformat.Stream) {
	const enabled, inMovie, soundVolume = 1, 2, 1 << 8
	_, duration, _ := m.durations(t)
	if m.mode == modeAVIF {
		if duration *= int64(m.loops); m.loops == 0 {
			duration = math.MaxInt64
		}
	}
	group, matrix := 0, identityMatrix
	if s != nil {
		if group = slices.Index(groupTypes, s.Type); m.perStream {
			group = s.Index
		}
		if side, ok := avcodec.UnpackSideData[avcodec.DisplayMatrix](s.SideData.Get(avcodec.SideDisplayMatrix)); ok {
			matrix = side
		}
	}
	flags, volume := uint32(inMovie), uint16(0)
	if t.enabled {
		flags |= enabled
	}
	if t.format.Type == avcodec.Audio {
		volume = soundVolume
	}
	version := timeVersion(t, duration)
	b.fullBox("tkhd", version, flags, func() {
		b.time(version, int64(m.time))
		b.time(version, int64(m.time))
		b.numbers(t.id, 0)
		b.time(version, m.headerDuration(t, duration))
		b.numbers(0, 0)
		b.halves(0, uint16(group), volume, 0)
		b.matrix(matrix)
		if s != nil && (t.format.Type == avcodec.Video || t.format.Type == avcodec.Subtitle) {
			b.numbers(m.displaySize(t, s))
		} else {
			b.numbers(0, 0)
		}
	})
}

// headerDuration returns the duration for the header of a track. The duration of a track without samples is zero, or not known
// in Smooth Streaming files.
//
// Parameters:
//   - t: the track.
//   - duration: the duration of its samples.
func (m *muxer) headerDuration(t *outputTrack, duration int64) int64 {
	switch {
	case len(t.samples) > 0:
		return duration
	case m.mode == modeISM:
		return -1
	}
	return 0
}

// displaySize returns the size of the video for a player, multiplied by 65536.
//
// Parameters:
//   - t: the track.
//   - s: its stream.
func (m *muxer) displaySize(t *outputTrack, s *avformat.Stream) (width, height uint32) {
	wide := int64(t.format.Width) << 16
	if t.mode&(modeMOV|modeAVIF) == 0 && s.Aspect.Num != 0 && s.Aspect.Den != 0 && t.height == t.format.Height {
		shown := avutil.Rescale(int64(s.Aspect.Num), wide, int64(s.Aspect.Den), avutil.RoundNearest)
		if shown != 0 && shown <= math.MaxUint32 {
			wide = shown
		}
	}
	if wide > math.MaxUint32 {
		m.warn("track width is too large")
		wide = 0
	}
	if t.height > math.MaxUint16 {
		m.warn("track height is too large")
		return uint32(wide), 0
	}
	return uint32(wide), uint32(t.height) << 16
}

// apertureBox writes the sizes of the video with the correct shape of the pixels.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) apertureBox(b *boxes) {
	f := t.format
	width := int64(0) // This is the result if the codec does not give the shape of the pixels.
	if f.SampleAspect.Den > 0 {
		width = avutil.Rescale(int64(f.SampleAspect.Num), int64(f.Width), int64(f.SampleAspect.Den), avutil.RoundNearest)
	}
	height := uint32(f.Height) << 16
	b.box("tapt", func() {
		b.fullBox("clef", 0, 0, func() { b.numbers(uint32(width)<<16, height) })
		b.fullBox("prof", 0, 0, func() { b.numbers(uint32(width)<<16, height) })
		b.fullBox("enof", 0, 0, func() { b.numbers(uint32(f.Width)<<16, height) })
	})
}

// editBox writes the edit list, which tells which part of a track a player must show and when.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
func (m *muxer) editBox(b *boxes, t *outputTrack) {
	const usualSpeed = 1 << 16
	_, _, duration := m.durations(t)
	version, flags := timeVersion(nil, duration), uint32(0)
	start, offset := t.start, t.first
	if len(t.samples) > 0 {
		if s := &t.samples[0]; start != s.dts || offset != int64(s.offset) && s.dts >= 0 {
			start, offset = s.dts, int64(s.offset)
		}
	}
	delay := int64(0)
	if m.mode == modeAVIF {
		offset = 0
		if m.loops != 1 {
			flags = 1 // The player repeats the list.
		}
	} else {
		delay = avutil.Rescale(start+offset, int64(m.scale), t.scale, avutil.RoundDown)
	}
	version = max(version, timeVersion(nil, delay))
	if delay <= 0 && m.mode != modeAVIF {
		// The offset is usually not negative, but the value -1 has a special meaning.
		if offset = -min(start, 0); t.immersive != nil && t.format.ID == avcodec.Opus {
			offset = avutil.Rescale(offset, 48000, int64(t.format.SampleRate), avutil.RoundNearest)
		}
		duration += delay
	}
	if m.has(fragmented) && !m.isFinal() {
		duration = 0 // The duration of all fragments is not known.
	}
	b.box("edts", func() {
		b.fullBox("elst", version, flags, func() {
			if delay > 0 {
				b.u32(2)
				b.time(version, delay) // An entry without samples.
				b.time(version, -1)
				b.u32(usualSpeed)
			} else {
				b.u32(1)
			}
			b.time(version, duration)
			b.time(version, offset)
			b.u32(usualSpeed)
		})
	})
}

// mediaBox writes the box with the properties of the samples.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
func (m *muxer) mediaBox(b *boxes, t *outputTrack) (err error) {
	duration, _, _ := m.durations(t)
	version := timeVersion(t, duration)
	b.box("mdia", func() {
		b.fullBox("mdhd", version, 0, func() {
			b.time(version, int64(m.time))
			b.time(version, int64(m.time))
			b.u32(uint32(t.scale))
			b.time(version, m.headerDuration(t, duration))
			b.halves(t.language, 0)
		})
		if version != 0 && t.mode == modeMOV {
			m.warn("FATAL error, file duration too long for timebase, this file will not be\nplayable with QuickTime. " +
				"Choose a different timebase with -video_track_timescale or a different container format")
		}
		m.handlerBox(b, t)
		b.box("minf", func() {
			t.mediaHeader(b)
			if t.mode == modeMOV {
				m.handlerBox(b, nil)
			}
			b.box("dinf", func() {
				b.fullBox("dref", 0, 0, func() {
					b.u32(1)
					b.fullBox("url ", 0, 1, func() {}) // The data is in the same file.
				})
			})
			err = m.sampleTable(b, t)
		})
	})
	return err
}

// handler returns the type of a track and its usual name.
//
// Parameters:
//   - t: the track, or nil for the location of the data.
func (m *muxer) handler(t *outputTrack) (kind, name string) {
	const dataKind, dataName = "url ", "DataHandler"
	switch {
	case t == nil:
		return dataKind, dataName
	case t.format.Type == avcodec.Video && t.mode == modeAVIF:
		if t == m.tracks[0] {
			return "pict", "PictureHandler"
		}
		return "auxv", "PictureHandler"
	case t.format.Type == avcodec.Video:
		return "vide", "VideoHandler"
	case t.format.Type == avcodec.Audio:
		return "soun", "SoundHandler"
	case t.format.Type == avcodec.Subtitle:
		switch t.tag {
		case tagEIA608, tagEIA708:
			return "clcp", "ClosedCaptionHandler"
		case tagTX3G:
			return "sbtl", "SubtitleHandler"
		case tagMP4S:
			return "subp", "SubtitleHandler"
		case tagTTML:
			return "subt", "SubtitleHandler"
		}
		return "text", "SubtitleHandler"
	case t.format.Tag == tagTimecode:
		return "tmcd", "TimeCodeHandler"
	case t.format.Tag == tagGoPro:
		return "meta", "GoPro MET"
	}
	m.warn("Unknown hdlr_type for %s, writing dummy values", tagText(t.format.Tag))
	return dataKind, dataName
}

// handlerBox writes the type of a track.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track, or nil for the location of the data.
func (m *muxer) handlerBox(b *boxes, t *outputTrack) {
	kind, name := m.handler(t)
	if t != nil && t.stream != nil {
		// Some players show this text as the title of the track.
		if title, ok := t.stream.Metadata.Get("handler_name"); ok && isText(title) {
			name = title
		}
	}
	if m.omitHandlers {
		name = ""
	}
	isOld := t == nil || t.mode == modeMOV // QuickTime puts the length before a text.
	b.fullBox("hdlr", 0, 0, func() {
		switch {
		case t == nil:
			b.text("dhlr")
		case isOld:
			b.text("mhlr")
		default:
			b.u32(0)
		}
		b.text(kind)
		b.zeros(12)
		if isOld {
			b.byte(byte(len(name)))
			b.text(name)
		} else {
			b.textZ(name)
		}
	})
}

// mediaHeader writes the box that depends on the type of the track.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) mediaHeader(b *boxes) {
	switch {
	case t.format.Type == avcodec.Video:
		graphics := uint16(0)
		if t.mode == modeMOV {
			switch t.format.Color.Alpha {
			case avutil.AlphaStraight:
				graphics = 0x100
			case avutil.AlphaPremultiplied:
				graphics = 0x102
			}
		}
		b.fullBox("vmhd", 0, 1, func() { b.halves(graphics, 0, 0, 0) })
	case t.format.Type == avcodec.Audio:
		b.fullBox("smhd", 0, 0, func() { b.u32(0) })
	case t.format.Type == avcodec.Subtitle && t.tag == tagTTML:
		b.fullBox("sthd", 0, 0, func() {})
	case t.format.Type == avcodec.Subtitle && (t.tag == tagPlainText || t.isCaption()), t.tag == tagGoPro,
		t.tag == tagTimecode && t.mode == modeMOV:
		t.generalMediaHeader(b)
	case t.format.Type == avcodec.Subtitle, t.tag == tagTimecode:
		b.fullBox("nmhd", 0, 0, func() {})
	}
}

// generalMediaHeader writes the box with the properties of a track that has no special box.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) generalMediaHeader(b *boxes) {
	b.box("gmhd", func() {
		b.fullBox("gmin", 0, 0, func() { b.halves(0x40, 0x8000, 0x8000, 0x8000, 0, 0) })
		if t.tag != tagEIA608 {
			// QuickTime needs this box for chapters. The meaning of the values is not known.
			b.box("text", func() {
				b.u16(1)
				b.numbers(0, 0, 0, 1, 0, 0, 0, 0x4000)
				b.u16(0)
			})
		}
		switch t.format.Tag {
		case tagTimecode:
			b.box("tmcd", func() {
				b.fullBox("tcmi", 0, 0, func() {
					const font = "Lucida Grande"
					b.halves(0, 0, 12, 0)                     // The font, the style and the size of the text.
					b.halves(0, 0, 0, 0xFFFF, 0xFFFF, 0xFFFF) // Black text on a white background.
					b.byte(byte(len(font)))
					b.text(font)
				})
			})
		case tagGoPro:
			b.box("gpmd", func() { b.u32(0) })
		}
	})
}

// descriptionTable writes the box with the sample descriptions.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
func (m *muxer) descriptionTable(b *boxes, t *outputTrack) (err error) {
	present := t.description
	defer func() { t.description = present }()
	start := len(*b)
	b.fullBox("stsd", 0, 0, func() {
		b.u32(uint32(len(t.descriptions)))
		for t.description = range t.descriptions {
			switch {
			case t.format.Type == avcodec.Video:
				err = m.videoDescription(b, t)
			case t.format.Type == avcodec.Audio:
				err = m.audioDescription(b, t)
			case t.format.Type == avcodec.Subtitle:
				err = m.subtitleDescription(b, t)
			case t.format.Tag == tagTimecode:
				err = t.timecodeDescription(b)
			case t.format.Tag == tagGoPro:
				b.simpleBox("gpmd", []byte{7: 1, 11: 0})
			}
			if err != nil {
				return
			}
		}
	})
	(*b)[start+8] = t.descriptionVersion
	return err
}

// subtitleDescription writes the sample description of a subtitle track.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
func (m *muxer) subtitleDescription(b *boxes, t *outputTrack) (err error) {
	b.box(tagText(t.tag), func() {
		b.zeros(6)
		b.u16(1) // The index of the data reference.
		switch {
		case t.format.ID == avcodec.DVDSubtitle:
			t.streamBox(b)
		case t.format.ID == "ttml" && t.format.Tag == tagTTML:
			b.textZ("http://www.w3.org/ns/ttml")
			b.zeros(2) // There is no schema, and there are no other types.
		case t.format.ID == "ttml" && t.format.Tag != tagTTMLISM:
			err = errors.New("the TTML stream has an unknown codec tag " + tagText(t.format.Tag))
			return
		case t.format.ID != "ttml":
			b.bytes(t.extradata())
		}
		if m.writeRates {
			t.rateBox(b)
		}
	})
	return err
}

// timecodeDescription writes the sample description of a track with timecodes.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) timecodeDescription(b *boxes) error {
	rate := t.stream.AverageRate
	if rate.Num <= 0 || rate.Den <= 0 {
		return errors.New("the frame rate of the timecode track is not known")
	}
	frames := (rate.Num + rate.Den/2) / rate.Den
	if frames > math.MaxUint8 {
		return errors.New("the frame rate is too large for a timecode")
	}
	b.box("tmcd", func() {
		b.numbers(0, 1, 0, t.flags, uint32(t.scale),
			uint32(avutil.Rescale(t.scale, int64(rate.Den), int64(rate.Num), avutil.RoundNearest)))
		b.byte(byte(frames))
		b.byte(0)
		reel, _ := t.stream.Metadata.Get("reel_name")
		if !isText(reel) || t.mode == modeMP4 || len(reel) >= math.MaxUint16 {
			b.u16(0)
			return
		}
		b.box("name", func() {
			b.halves(uint16(len(reel)), t.language)
			b.text(reel)
		})
	})
	return nil
}

// bitRates contains the size of the decoder's buffer in bytes, and bit rates.
type bitRates struct{ buffer, most, mean uint32 }

// bitRates calculates the bit rates of a track.
func (t *outputTrack) bitRates() (r bitRates) {
	limits, hasLimits := avcodec.CodedPicture{}, false
	if t.stream != nil {
		limits, hasLimits = avcodec.UnpackSideData[avcodec.CodedPicture](t.stream.SideData.Get(avcodec.SideCPBProperties))
	}
	if t.duration != 0 {
		size := uint64(0)
		for i := range t.samples {
			size += uint64(t.samples[i].size)
		}
		r.mean = uint32(size * 8 * uint64(t.scale) / uint64(t.duration))
	}
	if r.mean == 0 { // The duration is not known at the start of a file with fragments.
		for _, rate := range []int64{limits.AverageRate, t.format.BitRate, limits.MaxRate} {
			if rate != 0 {
				r.mean = uint32(rate)
				break
			}
		}
	}
	r.most = uint32(max(t.format.BitRate, int64(r.mean)))
	if hasLimits {
		if limits.AverageRate == 0 {
			r.mean = 0 // The bit rate changes.
		}
		r.most = uint32(max(int64(r.most), limits.MaxRate))
		r.buffer = uint32(limits.BufferSize / 8)
	}
	return r
}

// rateBox writes the bit rates.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) rateBox(b *boxes) {
	if r := t.bitRates(); r != (bitRates{}) {
		b.box("btrt", func() { b.numbers(r.buffer, r.most, r.mean) })
	}
}

// streamBox writes the description of the stream for MPEG-4 codecs.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) streamBox(b *boxes) {
	const subtitles, audio, video = 0x38<<2 | 1, 5<<2 | 1, 4<<2 | 1
	const configSize, layerSize = 13, 1
	var private []byte
	switch t.format.ID {
	case "aac", "mp4als", "mpeg4", avcodec.Vorbis, avcodec.DVDSubtitle:
		private = t.extradata()
	}
	privateSize := 0
	if len(private) > 0 {
		privateSize = descriptorSize + len(private)
	}
	object := byte(firstTag(isom.ObjectTypes, t.format.ID))
	if (t.format.ID == avcodec.MP2 || t.format.ID == avcodec.MP3) && t.format.SampleRate > 24000 {
		object = 0x6B // MPEG-1 audio.
	}
	kind := byte(video)
	if t.format.ID == avcodec.DVDSubtitle {
		kind = subtitles
	} else if t.format.Type == avcodec.Audio {
		kind = audio
	}
	rates := t.bitRates()
	b.fullBox("esds", 0, 0, func() {
		b.descriptor(3, 3+descriptorSize+configSize+privateSize+descriptorSize+layerSize)
		b.u16(uint16(t.id))
		b.byte(0)
		b.descriptor(4, configSize+privateSize)
		b.byte(object)
		b.u32(uint32(kind)<<24 | rates.buffer&0xFFFFFF)
		b.numbers(rates.most, rates.mean)
		if privateSize > 0 {
			b.descriptor(5, len(private))
			b.bytes(private)
		}
		b.descriptor(6, layerSize)
		b.byte(2)
	})
}

// protectionHeaders writes the data that the systems for digital rights need.
//
// Parameters:
//   - b: the function adds the boxes to this buffer.
func (t *outputTrack) protectionHeaders(b *boxes) {
	const headerSize = 16
	big, data := binary.BigEndian, t.stream.SideData.Get(avcodec.SideEncryptionInit)
	if len(data) < 4 {
		return
	}
	for data = data[4:]; len(data) >= headerSize; {
		names := uint64(big.Uint32(data)) // The system is before the names of the keys.
		count := big.Uint32(data[4:])
		contents := names + uint64(count)*uint64(big.Uint32(data[8:]))
		size := big.Uint32(data[12:])
		end := contents + uint64(size)
		if data = data[headerSize:]; end > uint64(len(data)) {
			return
		}
		if count != 0 || size != 0 {
			b.fullBox("pssh", 1, 0, func() {
				b.bytes(data[:names])
				b.u32(count)
				b.bytes(data[names:contents])
				b.u32(size)
				b.bytes(data[contents:end])
			})
		}
		data = data[end:]
	}
}
