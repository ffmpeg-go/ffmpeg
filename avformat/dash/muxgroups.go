// Adaptation sets of the DASH muxer
// Copyright (c) 2014 Martin Storsjo
// Copyright (c) 2018 Akamai Technologies, Inc.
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

// Ported to Go from libavformat/dashenc.c in FFmpeg 9.1.

package dash

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// group is an adaptation set: streams with the same contents. A player uses only one of them at a time.
type group struct {
	id         int
	descriptor string // An XML element for the manifest, or empty.
	kind       avcodec.MediaType
	hasKind    bool
	streams    []*representation
	trick      int // The number of the set for which this set is a fast preview, or -1.

	length, fragmentLength int64 // In microseconds. They are zero if the user did not give them.
	fragments              fragmentation
	longestFragment        int64
	metadata               avutil.Dict

	lowestRate, highestRate avutil.Rational // The limits of the frame rates, or zero.
	rateUnknown             bool            // A stream has no frame rate.
	width, height           int             // The largest dimensions.
	aspect                  avutil.Rational // The shape of the picture, or zero.
}

// mostInDVB is the largest number of adaptation sets, and of streams in a set, in the profile DVB-DASH.
const mostInDVB = 16

// addGroup adds an adaptation set.
//
// Parameters:
//   - id: its number.
func (m *muxer) addGroup(id int) (*group, error) {
	if m.has(profileDVB) && len(m.groups) >= mostInDVB {
		return nil, fmt.Errorf("the DVB-DASH profile allows a maximum of %d adaptation sets", mostInDVB)
	}
	g := &group{id: id, fragments: inherited, trick: -1}
	m.groups = append(m.groups, g)
	return g, nil
}

// addStream puts a stream into an adaptation set. The first stream selects the type of the set.
//
// Parameters:
//   - g: the set.
//   - r: the stream.
func (m *muxer) addStream(g *group, r *representation) error {
	if !g.hasKind {
		g.kind, g.hasKind = r.stream.Type, true
	}
	switch {
	case g.kind != r.stream.Type:
		return fmt.Errorf("the codec type of stream %d is different from the other streams of the adaptation set", r.index)
	case r.group != nil:
		return fmt.Errorf("stream %d is already assigned to an adaptation set", r.index)
	case m.has(profileDVB) && len(g.streams) >= mostInDVB:
		return fmt.Errorf("the DVB-DASH profile allows a maximum of %d streams in an adaptation set", mostInDVB)
	}
	r.group = g
	g.streams = append(g.streams, r)
	return nil
}

// parseGroups puts all streams into adaptation sets. If the user did not give the option, each stream has its own set.
func (m *muxer) parseGroups() error {
	if m.sets == "" {
		for i, r := range m.representations {
			g, err := m.addGroup(i)
			if err != nil {
				return err
			}
			if err := m.addStream(g, r); err != nil {
				return err
			}
		}
		return nil
	}
	for text := strings.TrimLeft(m.sets, " "); text != ""; text = strings.TrimLeft(text, " ") {
		var err error
		if text, err = m.parseGroup(text); err != nil {
			return fmt.Errorf("option adaptation_sets: %w", err)
		}
	}
	for _, r := range m.representations {
		if r.group == nil {
			return fmt.Errorf("stream %d is not mapped to an adaptation set", r.index)
		}
	}
	for _, g := range m.groups {
		if g.trick >= 0 && !slices.ContainsFunc(m.groups, func(other *group) bool { return other.id == g.trick }) {
			return fmt.Errorf("the adaptation set %d for trick_id of set %d does not exist", g.trick, g.id)
		}
	}
	return nil
}

// cut divides a text at the first of some characters. The rest does not contain the character.
//
// Parameters:
//   - text: the text.
//   - ends: the characters.
func cut(text, ends string) (value string, end byte, rest string) {
	at := strings.IndexAny(text, ends)
	if at < 0 {
		return text, 0, ""
	}
	return text[:at], text[at], text[at+1:]
}

// parseGroup reads one adaptation set, such as "id=0,seg_duration=2,frag_type=none,streams=0,1". The result is the text after it.
//
// Parameters:
//   - text: the text.
func (m *muxer) parseGroup(text string) (rest string, err error) {
	text, found := strings.CutPrefix(text, "id=")
	if !found {
		return "", fmt.Errorf("%q must start with id=", text)
	}
	value, _, text := cut(text, ",")
	id, err := strconv.Atoi(value)
	if err != nil || id < 0 || id > len(m.groups) {
		return "", fmt.Errorf("%q is not a valid value for an adaptation set id", value)
	}
	g, err := m.addGroup(id)
	if err != nil {
		return "", err
	}
	inStreams := false
	for text = strings.TrimLeft(text, " "); text != ""; text = strings.TrimLeft(text, " ") {
		if name, after, found := strings.Cut(text, "="); found && isSetting(name) {
			if inStreams = name == "streams"; inStreams {
				text = after
			} else if text, err = g.parseSetting(name, after); err != nil {
				return "", err
			}
			continue
		}
		if !inStreams {
			return "", fmt.Errorf("%q is not correct", text)
		}
		value, end, after := cut(text, " ,")
		if err := m.selectStreams(g, value); err != nil {
			return "", err
		}
		if text = after; end == ' ' {
			break
		}
	}
	return text, nil
}

// settings are the names that an adaptation set can have after its number.
var settings = []string{"seg_duration", "frag_duration", "frag_type", "descriptor", "trick_id", "streams"}

// isSetting tells if a text is one of [settings].
//
// Parameters:
//   - name: the text.
func isSetting(name string) bool { return slices.Contains(settings, name) }

// parseSetting reads one value of an adaptation set. The result is the text after it.
//
// Parameters:
//   - name: the name of the value.
//   - text: the text that starts with the value.
func (g *group) parseSetting(name, text string) (rest string, err error) {
	if name == "descriptor" {
		// The descriptor can contain commas.
		descriptor, end, rest := cut(text, ">")
		if end == 0 || rest == "" {
			return "", errors.New("the descriptor must be an XML element without contents")
		}
		g.descriptor = descriptor + ">"
		return rest[1:], nil
	}
	value, _, rest := cut(text, ",")
	switch name {
	case "seg_duration":
		g.length, err = avutil.ParseDuration(value)
	case "frag_duration":
		g.fragmentLength, err = avutil.ParseDuration(value)
	case "frag_type":
		var known bool
		if g.fragments, known = fragmentationNames[value]; !known {
			err = fmt.Errorf("unable to parse %q as fragment type", value)
		}
	case "trick_id":
		g.trick, err = strconv.Atoi(value)
		if err == nil && g.trick < 0 {
			err = fmt.Errorf("%d is not a valid adaptation set id", g.trick)
		}
	}
	return rest, err
}

// selectStreams adds the streams that the user selected to an adaptation set.
//
// Parameters:
//   - g: the set.
//   - value: the number of a stream, or "v" or "a" for all streams of a type.
func (m *muxer) selectStreams(g *group, value string) error {
	kinds := map[byte]avcodec.MediaType{'v': avcodec.Video, 'a': avcodec.Audio}
	if value != "" && !g.hasKind {
		if kind, all := kinds[value[0]]; all {
			for _, r := range m.representations {
				if r.stream.Type != kind {
					continue
				}
				if err := m.addStream(g, r); err != nil {
					return err
				}
			}
			return nil
		}
	}
	index, err := strconv.Atoi(value)
	if err != nil || index < 0 || index >= len(m.representations) {
		return fmt.Errorf("selected stream %q not found", value)
	}
	return m.addStream(g, m.representations[index])
}

// measure adds the properties of a video stream to its adaptation set.
//
// Parameters:
//   - r: the stream.
func (g *group) measure(r *representation) error {
	s := r.stream
	if rate := s.AverageRate; rate.Num <= 0 {
		g.rateUnknown = true
	} else {
		if g.lowestRate.Num == 0 || rate.Compare(g.lowestRate) < 0 {
			g.lowestRate = rate
		}
		if g.highestRate.Num == 0 || g.highestRate.Compare(rate) < 0 {
			g.highestRate = rate
		}
	}
	g.width, g.height = max(g.width, s.Width), max(g.height, s.Height)
	aspect, _ := avutil.Reduce(int64(s.Width)*int64(r.pixel.Num), int64(s.Height)*int64(r.pixel.Den), 1024*1024)
	if g.aspect.Num != 0 && aspect.Compare(g.aspect) != 0 {
		return fmt.Errorf("the streams of the adaptation set %d must have the same aspect ratio", g.id)
	}
	g.aspect = aspect
	return nil
}
