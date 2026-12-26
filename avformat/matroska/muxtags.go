// Metadata, chapters and index of the Matroska muxer
// Copyright (c) 2007 David Conrad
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

// Ported to Go from libavformat/matroskaenc.c in FFmpeg 9.1.

package matroska

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/language"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the numbers of the elements for metadata, and of the targets that metadata can have.
const (
	idTag        = 0x7373
	idTagTargets = 0x63C0
	idTagValue   = 0x67C8
	idTagName    = 0x45A3
	idTagText    = 0x4487

	targetFile       = 0
	targetTrack      = 0x63C5
	targetChapter    = 0x63C4
	targetAttachment = 0x63C6
)

// These are the sizes of the tag with the duration of a track.
const (
	durationTextSize = 19 // The size of 00:00:00.000000000 with one more digit for the seconds.
	durationTagSize  = 2 + 1 + (2 + 1 + 8) + (2 + 1 + durationTextSize)
)

// tagIsElement tells if a tag has its own element in the file. Then it is not a part of the usual metadata.
//
// Parameters:
//   - name: the name of the tag.
//   - target: the target of the metadata.
func tagIsElement(name string, target uint32) bool {
	switch strings.ToLower(name) {
	case "title", "stereo_mode", "creation_time", "encoding_tool", "duration":
		return true
	case "language":
		return target == targetTrack
	case "filename", "mimetype":
		return target == targetAttachment
	}
	return false
}

// addTags adds the metadata of one target. It returns the changed elements, and nil if there are no elements at all.
//
// Parameters:
//   - section: the element with all metadata, or nil if it does not exist.
//   - tags: the metadata.
//   - target: the number of the element for the target, or targetFile.
//   - uid: the identifier of the target.
//   - reserved: the number of bytes to reserve after the metadata, or zero.
func (m *muxer) addTags(section elements, tags *avutil.Dict, target uint32, uid uint64, reserved int) elements {
	tags.ToNative(tagNames)
	var e elements
	e.master(idTagTargets, func() {
		if target != targetFile {
			e.uid(target, uid)
		}
	})
	empty := len(e)
	for name, value := range tags.All() {
		if !tagIsElement(name, target) {
			addTag(&e, name, value)
		}
	}
	if reserved > 0 {
		e.void(reserved)
	}
	if len(e) == empty {
		return section
	}
	if section == nil {
		section = m.newSection(elements{})
	}
	section.binary(idTag, e)
	return section
}

// addTag adds one tag.
//
// Parameters:
//   - e: the elements.
//   - name: the name of the tag. It can have a hyphen and a language at its end.
//   - value: the value of the tag.
func addTag(e *elements, name, value string) {
	code := ""
	if i := strings.LastIndexByte(name, '-'); i >= 0 {
		if code = language.Convert(name[i+1:], language.Bibliographic); code != "" {
			name = name[:i]
		}
	}
	// The change to capital letters applies only to ASCII letters.
	name = strings.Map(func(c rune) rune {
		switch {
		case c == ' ':
			return '_'
		case c >= 'a' && c <= 'z':
			return c - 'a' + 'A'
		}
		return c
	}, name)
	e.master(idTagValue, func() {
		e.text(idTagName, name)
		if code != "" {
			e.text(0x447A, code)
		}
		e.text(idTagText, value)
	})
}

// writeTags writes the metadata of the file, the tracks and the attachments. The metadata of the chapters can already be in
// the element.
func (m *muxer) writeTags() {
	m.tagsExist = true
	data := m.addTags(m.tags.data, &m.out.Metadata, targetFile, 0, 0)
	for _, t := range m.tracks {
		if t.Type == avcodec.Attachment {
			continue
		}
		reserved := 0
		if m.seekable {
			reserved = durationTagSize
		}
		if data = m.addTags(data, &t.Metadata, targetTrack, t.uid, reserved); m.seekable {
			t.durationPosition = len(data) - reserved
		}
	}
	if !m.webM {
		for _, t := range m.tracks {
			if t.Type == avcodec.Attachment {
				data = m.addTags(data, &t.Metadata, targetAttachment, t.uid, 0)
			}
		}
	}
	if m.tags.data = data; data != nil {
		m.writeFirst(idTags, &m.tags)
	}
}

// completeTags writes the durations of the tracks.
func (m *muxer) completeTags() {
	for _, t := range m.tracks {
		if t.durationPosition == 0 {
			continue
		}
		seconds := float64(t.end) * t.TimeBase.Float()
		whole := int(seconds)
		text := fmt.Sprintf("%02d:%02d:%012.9f", whole/3600, whole/60%60, math.Mod(seconds, 60))
		value := make([]byte, durationTextSize)
		copy(value, text)
		m.tags.data.replace(t.durationPosition, func(e *elements) {
			e.master(idTagValue, func() {
				e.text(idTagName, "DURATION")
				e.binary(idTagText, value)
			})
		})
	}
}

// writeChapters writes the chapters if there are some and if they are not in the file.
func (m *muxer) writeChapters() error {
	chapters := m.out.Chapters
	if len(chapters) == 0 || m.chaptersExist {
		return nil
	}
	data := m.newSection(nil)
	var late elements // The metadata of chapters that the program adds after the start of the file.
	newIDs := !uniqueIDs(chapters)
	var err error
	data.fixedMaster(0x45B9, func() {
		if !m.webM {
			data.uint(0x45DB, 1) // This is the default edition.
		}
		for i, c := range chapters {
			start := avutil.RescaleTime(c.Start, c.TimeBase, nanoseconds)
			end := avutil.RescaleTime(c.End, c.TimeBase, nanoseconds)
			if start < 0 || start > end {
				err = fmt.Errorf("invalid chapter start (%d) or end (%d): %w", start, end, avutil.ErrInvalidData)
				return
			}
			uid := uint64(c.Code)
			if newIDs {
				uid = uint64(i) + 1
			}
			data.master(0xB6, func() {
				data.uint(0x73C4, uid)
				data.uint(0x91, uint64(start))
				data.uint(0x92, uint64(end))
				if title, found := c.Metadata.Get("title"); found {
					data.master(0x80, func() {
						data.text(0x85, title)
						data.text(0x437C, "und")
					})
				}
			})
			switch {
			case m.webM:
			case m.tagsExist:
				late = m.addTags(late, &c.Metadata, targetChapter, uid, 0)
			default:
				m.tags.data = m.addTags(m.tags.data, &c.Metadata, targetChapter, uid, 0)
			}
		}
	})
	if err != nil {
		return err
	}
	m.chaptersExist = true
	if m.writeListed(idChapters, data, 0); late != nil {
		m.writeListed(idTags, late, 0)
	}
	return nil
}

// uniqueIDs tells if each chapter has a different identifier that is not zero.
//
// Parameters:
//   - chapters: the chapters.
func uniqueIDs(chapters []*avformat.Chapter) bool {
	seen := map[int64]bool{0: true}
	for _, c := range chapters {
		if seen[c.Code] {
			return false
		}
		seen[c.Code] = true
	}
	return true
}

// outputCue is an entry of the index.
type outputCue struct {
	track    *outputTrack
	time     int64
	cluster  int64 // The position of the cluster in the segment.
	block    int64 // The position of the block in the cluster.
	duration int64 // Zero if it is not necessary.
}

// addCue adds an entry to the index. The entries stay in the order of time.
//
// Parameters:
//   - c: the entry.
func (m *muxer) addCue(c outputCue) {
	if c.time < 0 {
		return
	}
	i := len(m.cues)
	for i > 0 && m.cues[i-1].time > c.time {
		i--
	}
	m.cues = slices.Insert(m.cues, i, c)
}

// cueSection makes the element with the index.
//
// Parameters:
//   - shift: the value to add to the positions of the clusters.
func (m *muxer) cueSection(shift int64) elements {
	data := m.newSection(nil)
	for i := 0; i < len(m.cues); {
		time := m.cues[i].time
		for _, t := range m.tracks {
			t.hasCue = false
		}
		data.master(0xBB, func() {
			data.uint(0xB3, uint64(time))
			for ; i < len(m.cues) && m.cues[i].time == time; i++ {
				c := &m.cues[i]
				if c.track.hasCue && c.track.Type != avcodec.Subtitle {
					continue
				}
				c.track.hasCue = true
				data.master(0xB7, func() {
					data.uint(0xF7, c.track.number)
					data.uint(0xF1, uint64(c.cluster+shift))
					data.uint(0xF0, uint64(c.block))
					if c.duration > 0 {
						data.uint(0xB2, uint64(c.duration))
					}
				})
			}
		})
	}
	return data
}

// errNoSpace tells that the file has no index because the space for it is too small. The file is usable.
var errNoSpace = errors.New("insufficient space reserved for the index")

// writeCues writes the index at the end of the file or in the space for it. The result is the end of the file.
func (m *muxer) writeCues() (end int64, err error) {
	w := m.out.Writer
	end = w.Tell()
	if len(m.cues) == 0 {
		return end, nil
	}
	reserved := int64(m.reservedCues)
	if reserved == 0 && !m.cuesToFront {
		m.writeListed(idCues, m.cueSection(0), 0)
		return w.Tell(), nil
	}
	// The positions become larger if the clusters move, and thus the index can become larger too.
	shift, data, size, needed := int64(0), elements(nil), 0, int64(0)
	for {
		data = m.cueSection(shift)
		size = lengthSize(len(data))
		if needed = int64(4 + size + len(data)); shift+reserved >= needed {
			break
		}
		if !m.cuesToFront {
			return end, fmt.Errorf("%w: %d < %d", errNoSpace, reserved, needed)
		}
		shift = needed - reserved
	}
	if shift > 0 {
		if err := w.MakeSpace(m.cuesPosition+reserved, shift); err != nil {
			return end, err
		}
		end += shift
	}
	w.SeekTo(m.cuesPosition)
	if reserved == needed+1 {
		size++ // An empty element with one byte is not possible.
		needed++
	}
	m.writeListed(idCues, data, size)
	if reserved > needed {
		w.Write(emptySpace(int(reserved - needed)))
	}
	return end, nil
}
