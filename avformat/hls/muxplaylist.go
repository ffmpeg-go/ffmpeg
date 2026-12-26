// Playlists of a stream
// Copyright (c) 2012, Luca Barbato
// Copyright (c) 2017 Akamai Technologies, Inc.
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

// Ported to Go from libavformat/hlsenc.c in FFmpeg 9.1.

package hls

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/attributes"
	"github.com/avsuite-go/ffmpeg/internal/m3u8"
	"github.com/avsuite-go/ffmpeg/internal/publish"
)

// entry is a segment in a playlist.
type entry struct {
	address, subtitle string // The complete addresses. The second one is empty if there are no subtitles.
	duration          float64
	discontinuity     bool
	m3u8.Range
	date    float64 // The date from the playlist of the last run of the program in seconds since 1970, or zero.
	key, iv string
	parts   []piece // The files with the parts of the segment.
}

// add adds the present segment to the playlist, and removes the oldest one if there are too many.
//
// Parameters:
//   - duration: the duration in seconds.
//   - size: the size in bytes.
func (r *feed) add(duration float64, size int64) error {
	m := r.m
	r.totalSize += size
	r.totalDuration += duration
	const shortest = 0.5 // The last segment can be very short. Then its bit rate has no meaning.
	if duration > shortest {
		r.most = max(r.most, int(8*float64(size)/duration))
	}
	if r.totalDuration > 0 {
		r.average = int(8 * float64(r.totalSize) / r.totalDuration)
	}
	e := &entry{address: r.file, duration: duration, discontinuity: r.discontinuity, Range: m3u8.Range{Size: size, Position: r.position}}
	r.discontinuity = false
	r.moveParts(e)
	if r.subtitles > 0 {
		e.subtitle = r.subtitleFile
	}
	if m.keys.given() {
		e.key, e.iv = r.key.address, r.key.iv
	}
	const most = 5000 // The search takes too much time in a longer list.
	same := func(other *entry) bool { return strings.EqualFold(other.address, e.address) }
	if !m.ranges() && len(r.segments) <= most && (slices.ContainsFunc(r.segments, same) || slices.ContainsFunc(r.old, same)) {
		m.out.Warn("Duplicated segment filename detected: " + e.address)
	}
	r.segments = append(r.segments, e)
	if m.limit == 0 {
		r.sequence++
	}
	if m.kind != m3u8.Live || m.listSize == 0 || len(r.segments) <= m.listSize {
		return nil
	}
	first := r.segments[0]
	r.segments = slices.Delete(r.segments, 0, 1)
	if first.date == 0 && r.segments[0].date == 0 {
		r.date += first.duration
	}
	if m.has(deleteSegments) && !m.has(singleFile) {
		r.old = slices.Insert(r.old, 0, first)
		return r.deleteOld()
	}
	return nil
}

// deleteOld deletes the files that a player no longer needs. A player with an old playlist can still read some of them.
func (r *feed) deleteOld() error {
	left := float32(0)
	for _, e := range r.segments {
		left += float32(e.duration)
	}
	for i, e := range r.old {
		left -= float32(e.duration)
		if left > -float32(e.duration) && i+1 < r.m.threshold {
			continue
		}
		unused := r.old[i+1:]
		r.old = r.old[: i+1 : i+1]
		for _, e := range unused {
			for _, address := range []string{e.address, e.subtitle} {
				if address == "" {
					continue
				}
				if err := r.m.remove(address); err != nil {
					return r.m.Tolerate(err)
				}
			}
		}
		break
	}
	return nil
}

// playlistVersion returns the version of the format that the playlist needs.
func (m *muxer) playlistVersion() int {
	switch {
	case m.mp4:
		return 7
	case m.has(independent):
		return 6
	case m.has(onlyKeyFrames) || m.ranges():
		return 4
	case m.has(roundDurations):
		return 2
	}
	return 3
}

// shownName returns the address of a segment in the playlist.
//
// Parameters:
//   - address: the complete address.
func (m *muxer) shownName(address string) string {
	if !m.makeDirectory {
		_, address = publish.Split(address)
	}
	return m.base + address
}

// publishSegments writes the playlist with the segments, and the one with the subtitles.
//
// Parameters:
//   - last: the stream is complete.
func (r *feed) publishSegments(last bool) error {
	m := r.m
	m.version = m.playlistVersion()
	header := m3u8.Header{
		Version: m.version, Cache: m.cache, Kind: m.kind, OnlyKeyFrames: m.has(onlyKeyFrames),
		Sequence: max(m.start, r.sequence-int64(len(r.segments))),
	}
	if m.ranges() {
		header.Sequence = 0
	}
	for _, e := range r.segments {
		if float64(header.Target) <= e.duration {
			header.Target = int(math.RoundToEven(e.duration))
		}
	}
	if m.partLength > 0 {
		header.Target = m.largestDuration(header.Target)
	}
	safe := m.has(temporaryFiles) || m.kind != m3u8.Fixed
	if err := m.Write(r.playlist, safe, r.playlistText(header, last)); err != nil {
		return err
	}
	if r.subtitlePlaylist != "" {
		if err := m.Write(r.subtitlePlaylist, safe, r.subtitleText(header, last)); err != nil {
			return err
		}
	}
	r.written = true
	if m.site != nil {
		p := progress{number: header.Sequence + int64(len(r.segments)), parts: len(r.list), ended: last}
		if next := r.nextPart(); next != "" {
			p.next, _ = m.site.name(next)
		}
		m.site.update(r.playlist, p)
	}
	const spare = 2 // A player with an old playlist can still read the parts of these segments.
	return r.deleteParts(len(r.segments) - r.firstWithParts(header.Target) + spare)
}

// publish writes the playlists after a complete segment.
//
// Parameters:
//   - last: the stream is complete.
func (r *feed) publish(last bool) error {
	m := r.m
	if err := r.publishSegments(last); err != nil {
		return err
	}
	if m.master == "" {
		return nil
	}
	if err := m.publishMaster(r, last); err != nil {
		m.out.Warn("Master playlist creation failed: " + err.Error())
	}
	return nil
}

// playlistText makes the playlist with the segments.
//
// Parameters:
//   - header: the first part.
//   - last: the stream is complete.
func (r *feed) playlistText(header m3u8.Header, last bool) []byte {
	m := r.m
	w := &m3u8.Writer{}
	w.Header(header)
	firstWithParts := len(r.segments)
	if r.length > 0 {
		firstWithParts = r.firstWithParts(header.Target)
		w.Delivery(r.partSeconds(), m.site != nil)
	}
	if m.has(discontinueStart) && header.Sequence == m.start {
		w.Discontinuity()
	}
	if r.videos > 0 && m.has(independent) {
		w.Independent()
	}
	date := r.date
	var before *entry
	for i, e := range r.segments {
		if m.keys.given() && (before == nil || before.key != e.key || !strings.EqualFold(before.iv, e.iv)) {
			w.Key(e.key, e.iv)
		}
		if m.mp4 && before == nil {
			if m.has(singleFile) {
				w.Map(m.baseName(e.address), &m3u8.Range{Size: r.initSize})
			} else {
				w.Map(r.initName, nil)
			}
		}
		before = e
		s := m3u8.Segment{
			Address: m.shownName(e.address), Discontinuity: e.discontinuity, Duration: e.duration, Rounded: m.has(roundDurations),
		}
		if m.ranges() {
			s.Part = &e.Range
		}
		if e.date != 0 {
			s.Date = m3u8.Date(e.date)
		} else if m.has(programDates) {
			s.Date = m3u8.Date(date)
			date += e.duration
		}
		if i >= firstWithParts {
			m.writeParts(w, e.parts)
		}
		w.Segment(s)
	}
	if !last {
		r.writeIncomplete(w)
	}
	if last && !m.has(omitEnd) {
		w.End()
	}
	return w.Bytes()
}

// baseName returns the address of a segment in the playlist without the text that the user puts before it.
//
// Parameters:
//   - address: the complete address.
func (m *muxer) baseName(address string) string {
	return strings.TrimPrefix(m.shownName(address), m.base)
}

// subtitleText makes the playlist with the subtitles.
//
// Parameters:
//   - header: the first part of the other playlist.
//   - last: the stream is complete.
func (r *feed) subtitleText(header m3u8.Header, last bool) []byte {
	w := &m3u8.Writer{}
	header.Kind, header.OnlyKeyFrames = m3u8.Live, false
	w.Header(header)
	for _, e := range r.segments {
		_, name := publish.Split(e.subtitle)
		s := m3u8.Segment{Address: r.m.base + name, Discontinuity: e.discontinuity, Duration: e.duration}
		if r.m.ranges() {
			s.Part = &e.Range
		}
		w.Segment(s)
	}
	if last && !r.m.has(omitEnd) {
		w.End()
	}
	return w.Bytes()
}

// publishMaster writes the master playlist, if this is necessary.
//
// Parameters:
//   - r: the variant with a new playlist.
//   - last: the stream is complete.
func (m *muxer) publishMaster(r *feed, last bool) error {
	if !m.masterWritten {
		if slices.ContainsFunc(m.feeds, func(r *feed) bool { return !r.written }) {
			return nil // All playlists must exist.
		}
	} else if !last && (r.index != 0 || m.masterRate == 0 || r.number%int64(m.masterRate) != 0) {
		return nil
	}
	text, err := m.masterText(last)
	if err != nil {
		return err
	}
	if err := m.Write(m.master, m.has(temporaryFiles) || m.masterRate != 0, text); err != nil {
		return err
	}
	m.masterWritten = true
	return nil
}

// masterText makes the master playlist.
//
// Parameters:
//   - last: the stream is complete. Then the program knows the exact bit rates.
func (m *muxer) masterText(last bool) ([]byte, error) {
	w := &m3u8.Writer{}
	w.Version(m.version)
	for _, c := range m.captionGroups {
		w.Captions(c.group, c.language, c.instream)
	}
	for _, r := range m.feeds {
		if !r.onlyAudio() {
			continue
		}
		address, err := relative(m.master, r.playlist)
		if err != nil {
			return nil, err
		}
		shown := m3u8.Rendition{
			Group: r.audioGroup, Name: fmt.Sprintf("audio_%d", r.index), Language: r.language, Address: address,
			Default: !m.hasDefault || r.isDefault,
		}
		for _, s := range r.streams {
			shown.Channels = max(shown.Channels, s.Layout.Channels)
		}
		w.Audio(shown)
	}
	subtitleGroup := "" // As in FFmpeg, the group is also valid for the next variants.
	for _, r := range m.feeds {
		video, audio := r.find(avcodec.Video), r.find(avcodec.Audio)
		if video == nil && audio == nil {
			m.out.Warn("Media stream not found")
			continue
		}
		address, err := relative(m.master, r.playlist)
		if err != nil {
			return nil, err
		}
		if r.audioGroup != "" {
			for _, other := range m.audioGroup(r.audioGroup) {
				if audio == nil || other.streams[0].BitRate > audio.BitRate {
					audio = other.streams[0]
				}
			}
		}
		v := m3u8.Variant{Address: address, Codecs: r.codecs, Bandwidth: r.most, Average: r.average}
		if !last {
			v.Bandwidth, v.Average = int(bitRate(video)+bitRate(audio)), 0
			v.Bandwidth += v.Bandwidth / 10
		}
		if audio != nil {
			v.Audio = r.audioGroup
		}
		if video != nil {
			v.Width, v.Height, v.Captions = video.Width, video.Height, m.captionGroup(r)
			if r.subtitleGroup != "" && r.subtitlePlaylist != "" {
				subtitleGroup = r.subtitleGroup
				if err := m.writeSubtitles(w, r); err != nil {
					return nil, err
				}
			}
		}
		v.Subtitles = subtitleGroup
		switch {
		case video == nil && m.hasDefault && m.hasVideo:
		case v.Bandwidth == 0:
			m.out.Warn("Bandwidth info not available, set audio and video bitrates")
		default:
			w.Variant(v)
		}
	}
	return w.Bytes(), nil
}

// writeSubtitles writes the subtitles of a variant to a master playlist.
//
// Parameters:
//   - w: the playlist.
//   - r: the variant.
func (m *muxer) writeSubtitles(w *m3u8.Writer, r *feed) error {
	address, err := relative(m.master, r.subtitlePlaylist)
	if err != nil {
		return err
	}
	name := r.subtitleName
	if name == "" {
		name = fmt.Sprintf("subtitle_%d", r.index)
	}
	w.Subtitles(m3u8.Rendition{
		Group: r.subtitleGroup, Name: name, Language: r.language, Address: address, Default: !m.hasDefault || r.isDefault,
	})
	return nil
}

// captionGroup returns the group of the closed captions of a variant, or an empty text.
//
// Parameters:
//   - r: the variant.
func (m *muxer) captionGroup(r *feed) string {
	if r.captionGroup == "" {
		return ""
	}
	if !slices.ContainsFunc(m.captionGroups, func(c captions) bool { return strings.EqualFold(c.group, r.captionGroup) }) {
		m.out.Warn(fmt.Sprintf("mapping ccgroup %s not found", r.captionGroup))
		return ""
	}
	return r.captionGroup
}

// bitRate returns the bit rate of a stream, or zero if it is not known.
//
// Parameters:
//   - s: the stream. It can be nil.
func bitRate(s *avformat.Stream) int64 {
	if s == nil || s.BitRate != 0 {
		if s == nil {
			return 0
		}
		return s.BitRate
	}
	limits, _ := avcodec.UnpackSideData[avcodec.CodedPicture](s.SideData.Get(avcodec.SideCPBProperties))
	return limits.MaxRate
}

// relative returns the address of a playlist relative to the master playlist.
//
// Parameters:
//   - master, address: the addresses.
func relative(master, address string) (string, error) {
	directory, _ := publish.Split(master)
	if len(address) < len(directory) || !strings.EqualFold(address[:len(directory)], directory) {
		return "", fmt.Errorf("the playlist %s is not below the directory of the master playlist %s", address, master)
	}
	return address[len(directory):], nil
}

// load reads the playlist from the last run of the program.
func (r *feed) load() error {
	text, err := r.m.Load(r.playlist)
	if err != nil {
		return err
	}
	lines := bufio.NewScanner(bytes.NewReader(text))
	if !lines.Scan() || strings.TrimRight(lines.Text(), " \t\r") != "#EXTM3U" {
		return fmt.Errorf("the file is not a playlist: %w", avutil.ErrInvalidData)
	}
	isSegment, duration, date := false, 0.0, 0.0
	for lines.Scan() {
		line := strings.TrimRight(lines.Text(), " \t\r")
		tag, value, _ := strings.Cut(line, ":")
		switch {
		case tag == "#EXT-X-MEDIA-SEQUENCE":
			number, _ := strconv.ParseInt(value, 10, 64)
			r.sequence = max(r.sequence, number)
		case strings.HasPrefix(line, "#EXT-X-DISCONTINUITY"):
			isSegment, r.discontinuity = true, true
		case tag == "#EXTINF":
			isSegment = true
			number, _, _ := strings.Cut(value, ",")
			duration, _ = strconv.ParseFloat(number, 64)
		case tag == "#EXT-X-KEY":
			values := attributes.Parse(value)
			r.key.address, r.key.iv = values["uri"], strings.TrimPrefix(strings.ToLower(values["iv"]), "0x")
		case tag == "#EXT-X-PROGRAM-DATE-TIME":
			t, err := parseDate(value)
			if err != nil {
				return err
			}
			date = t
		case line == "" || line[0] == '#' || !isSegment:
		default:
			isSegment = false
			if err := r.loadSegment(line, duration, date); err != nil {
				return err
			}
			if date != 0 {
				date += duration
			}
		}
	}
	return lines.Err()
}

// loadSegment adds a segment from the last run of the program to the playlist.
//
// Parameters:
//   - address: the address in the playlist.
//   - duration: the duration in seconds.
//   - date: the date in seconds since 1970, or zero.
func (r *feed) loadSegment(address string, duration, date float64) error {
	if r.file = address; !r.m.makeDirectory {
		_, name := publish.Split(address)
		r.file = r.segmentDirectory() + name
	}
	if r.subtitles > 0 {
		r.subtitleFile, _ = expandNumber(r.subtitlePattern, 'd', segmentNumber(address))
	}
	err := r.add(duration, 0)
	r.segments[len(r.segments)-1].date = date
	return err
}

// segmentNumber returns the number before the extension of a name, or -1.
//
// Parameters:
//   - name: the name.
func segmentNumber(name string) int64 {
	short := withoutExtension(name)
	digits := short[len(strings.TrimRight(short, "0123456789")):]
	if number, err := strconv.ParseInt(digits, 10, 32); err == nil && short != name {
		return number
	}
	return -1
}

// parseDate reads the date of a segment. As in FFmpeg, it ignores the time zone and uses the zone of the computer.
//
// Parameters:
//   - text: the date, such as "2026-01-31T10:00:00.250+0100".
func parseDate(text string) (float64, error) {
	const layout = "2006-01-02T15:04:05"
	if len(text) < len(layout) {
		return 0, errors.New("the date of a segment is not correct")
	}
	t, err := time.ParseInLocation(layout, text[:len(layout)], time.Local)
	if err != nil {
		return 0, err
	}
	seconds := float64(t.Unix())
	if fraction := text[len(layout):]; strings.HasPrefix(fraction, ".") {
		digits := fraction[:1+len(fraction[1:])-len(strings.TrimLeft(fraction[1:], "0123456789"))]
		if part, err := strconv.ParseFloat("0"+digits, 64); err == nil {
			seconds += part
		}
	}
	return seconds, nil
}
