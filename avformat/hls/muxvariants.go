// Variants of a master playlist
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
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
)

// captions is a stream of closed captions that is a part of a video stream.
type captions struct{ group, language, instream string }

// parseMaps reads the options that divide the streams into variants.
func (m *muxer) parseMaps() error {
	for _, text := range strings.Fields(m.captions) {
		c, err := parseCaptions(text)
		if err != nil {
			return err
		}
		m.captionGroups = append(m.captionGroups, c)
	}
	for i, text := range strings.Fields(m.variants) {
		r := newFeed(m, i)
		if err := m.parseVariant(r, text); err != nil {
			return err
		}
		m.feeds = append(m.feeds, r)
	}
	if m.variants == "" {
		r := newFeed(m, 0)
		if len(m.captionGroups) > 0 {
			r.captionGroup = m.captionGroups[0].group
		}
		for _, s := range m.out.Streams {
			m.addStream(r, s)
		}
		m.feeds = []*feed{r}
	}
	return nil
}

// parseCaptions reads one entry of the option "cc_stream_map".
//
// Parameters:
//   - text: the entry, such as "ccgroup:cc,instreamid:CC1,language:en".
func parseCaptions(text string) (c captions, err error) {
	for pair := range strings.SplitSeq(text, ",") {
		name, value, _ := strings.Cut(pair, ":")
		switch name {
		case "ccgroup":
			c.group = value
		case "instreamid":
			c.instream = value
		case "language":
			c.language = value
		case "":
		default:
			return c, fmt.Errorf("%q is not possible in cc_stream_map", pair)
		}
	}
	if c.group == "" || c.instream == "" {
		return c, fmt.Errorf("the entry %q in cc_stream_map must have ccgroup and instreamid", text)
	}
	for prefix, most := range map[string]int{"CC": 4, "SERVICE": 63} {
		if digits, ok := strings.CutPrefix(c.instream, prefix); ok {
			if number, err := strconv.Atoi(digits); err == nil && number >= 1 && number <= most {
				return c, nil
			}
		}
	}
	return c, fmt.Errorf("the captions %q are not from CC1 to CC4 or from SERVICE1 to SERVICE63", c.instream)
}

// parseVariant reads one entry of the option "var_stream_map".
//
// Parameters:
//   - r: gets the values.
//   - text: the entry, such as "v:0,a:0,name:high".
func (m *muxer) parseVariant(r *feed, text string) error {
	texts := map[string]*string{
		"language": &r.language, "name": &r.name, "sname": &r.subtitleName, "agroup": &r.audioGroup, "sgroup": &r.subtitleGroup,
		"ccgroup": &r.captionGroup,
	}
	kinds := map[string]avcodec.MediaType{"v": avcodec.Video, "a": avcodec.Audio, "s": avcodec.Subtitle}
	for pair := range strings.SplitSeq(text, ",") {
		if pair == "" {
			continue
		}
		name, value, _ := strings.Cut(pair, ":")
		if destination := texts[name]; destination != nil {
			*destination = value
			continue
		}
		if name == "default" {
			r.isDefault, m.hasDefault = strings.HasPrefix(value, "1") || strings.HasPrefix(strings.ToUpper(value), "YES"), true
			continue
		}
		kind, known := kinds[name]
		number, err := strconv.ParseUint(value, 10, 31)
		if !known || err != nil {
			return fmt.Errorf("%q is not possible in var_stream_map", pair)
		}
		s := m.findStream(kind, int(number))
		if s == nil {
			return fmt.Errorf("there is no stream for %q in var_stream_map", pair)
		}
		if m.routes[s.Index].feed != nil {
			return fmt.Errorf("the stream %q occurs more than one time in var_stream_map", pair)
		}
		m.hasVideo = m.hasVideo || kind == avcodec.Video
		m.addStream(r, s)
	}
	return nil
}

// findStream returns the stream with a number, or nil.
//
// Parameters:
//   - kind: the type. The function counts only these streams.
//   - number: the number.
func (m *muxer) findStream(kind avcodec.MediaType, number int) *avformat.Stream {
	for _, s := range m.out.Streams {
		if s.Type != kind {
			continue
		}
		if number == 0 {
			return s
		}
		number--
	}
	return nil
}

// addStream adds a stream to a variant.
//
// Parameters:
//   - r: the variant.
//   - s: the stream.
func (m *muxer) addStream(r *feed, s *avformat.Stream) {
	switch s.Type {
	case avcodec.Video:
		if r.videos++; r.videos == 1 {
			r.reference = s
		} else {
			m.out.Warn("More than a single video stream present, expect issues decoding it.")
		}
	case avcodec.Subtitle:
		r.subtitles++
	}
	r.streams = append(r.streams, s)
	m.routes[s.Index].feed = r
}

// audioGroup returns the variants that are the audio streams of a group.
//
// Parameters:
//   - name: the name of the group.
func (m *muxer) audioGroup(name string) (found []*feed) {
	for _, r := range m.feeds {
		if r.onlyAudio() && strings.EqualFold(r.audioGroup, name) {
			found = append(found, r)
		}
	}
	return found
}

// onlyAudio tells if a variant is an audio stream for other variants.
func (r *feed) onlyAudio() bool {
	return r.videos == 0 && r.subtitles == 0 && r.audioGroup != "" && len(r.streams) > 0
}

// find returns the first stream of a type after a comparison, or nil. A variant usually has only one such stream.
//
// Parameters:
//   - kind: the type.
func (r *feed) find(kind avcodec.MediaType) (found *avformat.Stream) {
	for _, s := range slices.Backward(r.streams) {
		if s.Type == kind {
			return s
		}
	}
	return nil
}
