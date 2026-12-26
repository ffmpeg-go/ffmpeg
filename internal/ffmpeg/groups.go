// Groups of streams in the output
// Copyright (c) 2000-2003 Fabrice Bellard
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

// Ported to Go from fftools/ffmpeg_mux_init.c and libavformat/options.c in FFmpeg 9.1.

package ffmpeg

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/iamf"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
)

// groupKind is the type of a group in the option -stream_group.
type groupKind int

// These are the types, with their numbers in FFmpeg.
const (
	groupAudioElement    groupKind = 1
	groupMixPresentation groupKind = 2
	groupLCEVC           groupKind = 4
	groupTrackReference  groupKind = 5
	groupGainMap         groupKind = 7
)

// groupKinds gives the names of the types.
var groupKinds = map[string]groupKind{
	"iamf_audio_element": groupAudioElement, "iamf_mix_presentation": groupMixPresentation,
	"lcevc": groupLCEVC, "tref": groupTrackReference, "gain_map": groupGainMap,
}

// configurable is a part of a group that the user can describe with keys and values.
type configurable interface {
	SetOptions(o *avutil.Options)
}

// addGroups makes the groups of streams from the options -stream_group.
func (f *outputFile) addGroups() error {
	for _, given := range f.options.optionSet["stream_group"] {
		if parts := splitParts(given.text, ","); len(parts) > 0 {
			if err := f.addGroup(parts[0], parts[1:]); err != nil {
				return fmt.Errorf("the option -stream_group %q: %w", parts[0], err)
			}
		}
	}
	return nil
}

// splitParts divides a text. It ignores empty parts, and the spaces and line ends before each part.
//
// Parameters:
//   - text: the text.
//   - separator: the character between two parts.
func splitParts(text, separator string) (parts []string) {
	for text = strings.TrimLeft(text, separator); text != ""; {
		part, rest, _ := strings.Cut(text, separator)
		parts = append(parts, part)
		text = strings.TrimLeft(strings.TrimLeft(rest, " \n\t\r"), separator)
	}
	return parts
}

// addGroup makes one group of streams.
//
// Parameters:
//   - text: the properties of the group, such as "type=tref:id=1:st=0:st=1". The property "map=FILE=GROUP" copies a group.
//   - parts: the descriptions of the parts of the group.
func (f *outputFile) addGroup(text string, parts []string) error {
	pairs, err := avutil.ParsePairs(text, "=", ":")
	if err != nil {
		return err
	}
	values := map[string]string{}
	var streams, groups []string
	for _, pair := range pairs {
		switch key, value := pair[0], pair[1]; key {
		case "st":
			streams = append(streams, value)
		case "stg":
			groups = append(groups, value)
		default:
			values[key] = value
		}
	}

	var source *avformat.StreamGroup
	if name, isCopy := values["map"]; isCopy {
		if len(parts) > 0 {
			return errors.New("Unexpected extra parameters when mapping a stream group")
		}
		if source, err = f.inputGroup(name); err != nil {
			return err
		}
		delete(values, "map")
		delete(values, "type")
	}
	g, err := f.newGroup(avutil.NewOptions(values), source)
	if err != nil {
		return err
	}
	for _, text := range streams {
		i, err := index(text, len(f.out.Streams))
		if err != nil {
			return fmt.Errorf("Invalid stream index: %w", err)
		}
		g.Add(f.out.Streams[i])
		switch g.Parameters.(type) {
		case *iamf.AudioElement, *iamf.MixPresentation:
			f.fixFrameSize(i)
		}
	}
	for _, text := range groups {
		i, err := index(text, g.Index)
		if err != nil {
			return fmt.Errorf("Invalid stream group index: %w", err)
		}
		for _, stream := range f.out.Groups[i].Streams() {
			g.Add(f.out.Streams[stream])
		}
	}
	if source != nil {
		return nil
	}
	switch p := g.Parameters.(type) {
	case *iamf.AudioElement:
		return describeElement(p, parts)
	case *iamf.MixPresentation:
		return f.describePresentation(p, f.out.Groups[:g.Index], parts)
	}
	return nil
}

// newGroup adds a group without streams to the file.
//
// Parameters:
//   - o: the properties of the group that are not lists.
//   - source: the group to copy, or nil.
func (f *outputFile) newGroup(o *avutil.Options, source *avformat.StreamGroup) (*avformat.StreamGroup, error) {
	g := &avformat.StreamGroup{Code: int64(o.Int("id", 0, 0, math.MaxInt))}
	g.Disposition = avutil.Option(o, "disposition", 0, func(s string) (avformat.Disposition, error) { return avformat.ParseDisposition(s, 0) })
	if source != nil {
		// The properties of the source have priority.
		if source.Code != 0 {
			g.Code = source.Code
		}
		if source.Disposition != 0 {
			g.Disposition = source.Disposition
		}
		var err error
		if g.Parameters, err = f.copyParameters(source.Parameters); err != nil {
			return nil, err
		}
		if c, hasOptions := g.Parameters.(configurable); hasOptions {
			c.SetOptions(o)
		}
	} else if g.Parameters = newParameters(avutil.Choice(o, "type", 0, groupKinds), o); g.Parameters == nil && o.Err() == nil {
		return nil, errors.New("the type of the group is necessary")
	}
	if err := o.Err(); err != nil {
		return nil, err
	}
	added := f.out.AddGroup(g.Code, g.Parameters)
	added.Disposition = g.Disposition
	return added, nil
}

// newParameters returns the relation between the streams of a new group, or nil if the type is not correct.
//
// Parameters:
//   - kind: the type of the group.
//   - o: the properties of the group.
func newParameters(kind groupKind, o *avutil.Options) avformat.GroupParameters {
	switch kind {
	case groupAudioElement:
		e := &iamf.AudioElement{Demixing: iamf.NewParameter(iamf.ParameterDemixing, 1), ReconGain: iamf.NewParameter(iamf.ParameterReconGain, 1)}
		e.SetOptions(o)
		return e
	case groupMixPresentation:
		m := &iamf.MixPresentation{}
		m.SetOptions(o)
		return m
	case groupTrackReference:
		return &avformat.TrackReference{Metadata: o.Int("metadata_index", 0, 0, math.MaxInt32)}
	case groupLCEVC, groupGainMap:
		v := &avformat.LayeredVideo{Kind: avformat.LayerLCEVC}
		if kind == groupGainMap {
			v.Kind = avformat.LayerGainMap
		}
		v.Enhancement = o.Int("el_index", o.Int("lcevc_index", 0, 0, math.MaxInt32), 0, math.MaxInt32)
		size := avutil.Option(o, "video_size", [2]int{}, func(s string) (size [2]int, err error) {
			size[0], size[1], err = avutil.ParseImageSize(s)
			return size, err
		})
		v.Width, v.Height = size[0], size[1]
		return v
	}
	return nil
}

// index reads the position of a stream or a group.
//
// Parameters:
//   - text: the number.
//   - count: the number of the streams or groups.
func index(text string, count int) (int, error) {
	i, rest, err := cmdutil.LeadingNumber(text)
	if err != nil || rest != "" || i < 0 || i >= int64(count) {
		return 0, fmt.Errorf("%q is not a number from 0 to %d", text, count-1)
	}
	return int(i), nil
}

// inputGroup finds a group in the inputs.
//
// Parameters:
//   - text: the number of the input and the position of the group, such as "0=1".
func (f *outputFile) inputGroup(text string) (*avformat.StreamGroup, error) {
	file, group, _ := strings.Cut(text, "=")
	inputs := f.conversion.inputs
	i, err := index(file, len(inputs))
	if err != nil {
		return nil, fmt.Errorf("Invalid input file index: %w", err)
	}
	groups := inputs[i].in.Groups
	if i, err = index(group, len(groups)); err != nil {
		return nil, fmt.Errorf("Invalid input stream group index: %w", err)
	}
	return groups[i], nil
}

// describe changes one part of a group. Each key must have a meaning for that part.
//
// Parameters:
//   - text: the keys and values.
//   - part: the part.
func describe(text string, part configurable) error {
	pairs, err := avutil.ParsePairs(text, "=", ":")
	if err != nil {
		return err
	}
	return describePairs(pairs, part)
}

// describePairs changes one part of a group. Refer to [describe].
//
// Parameters:
//   - pairs: the keys and values.
//   - part: the part.
func describePairs(pairs [][2]string, part configurable) error {
	values := map[string]string{}
	for _, pair := range pairs {
		values[pair[0]] = pair[1]
	}
	o := avutil.NewOptions(values)
	part.SetOptions(o)
	return o.Err()
}

// describeElement adds the layers and the parameters of an audio element.
//
// Parameters:
//   - e: the audio element.
//   - parts: the descriptions, such as "layer=ch_layout=stereo".
func describeElement(e *iamf.AudioElement, parts []string) error {
	for _, text := range parts {
		var part configurable
		kind, values, _ := strings.Cut(text, "=")
		switch kind {
		case "layer":
			l := iamf.NewLayer()
			e.Layers = append(e.Layers, l)
			part = l
		case "demixing":
			part = e.Demixing
		case "recon_gain":
			part = e.ReconGain
		default:
			return fmt.Errorf("Unknown layer key %s.", kind)
		}
		if err := describe(values, part); err != nil {
			return fmt.Errorf("%q: %w", text, err)
		}
	}
	if len(e.Layers) == 0 {
		return errors.New("No layer in audio element specification")
	}
	return nil
}

// describePresentation adds the submixes of a mix presentation.
//
// Parameters:
//   - m: the mix presentation.
//   - groups: the groups before this one. The audio elements must be in this list.
//   - parts: the descriptions, such as "submix=parameter_id=1|element=stg=0|layout=sound_system=stereo".
func (f *outputFile) describePresentation(m *iamf.MixPresentation, groups []*avformat.StreamGroup, parts []string) error {
	for _, text := range parts {
		values, isSubmix := strings.CutPrefix(text, "submix=")
		if !isSubmix {
			return fmt.Errorf("No submix in mix presentation specification %q", text)
		}
		s := iamf.NewSubmix()
		s.Output = iamf.NewParameter(iamf.ParameterMixGain, 0)
		m.Submixes = append(m.Submixes, s)
		for _, part := range splitParts(values, "|") {
			if err := describeSubmix(s, groups, part); err != nil {
				return fmt.Errorf("%q: %w", part, err)
			}
		}
		if len(s.Elements) == 0 {
			return fmt.Errorf("No audio elements in submix specification %q", values)
		}
	}
	return nil
}

// describeSubmix changes a submix, or adds an element or a layout to it.
//
// Parameters:
//   - s: the submix.
//   - groups: the groups that can be elements.
//   - text: the description.
func describeSubmix(s *iamf.Submix, groups []*avformat.StreamGroup, text string) error {
	if values, isLayout := strings.CutPrefix(text, "layout="); isLayout {
		l := iamf.NewSubmixLayout()
		s.Layouts = append(s.Layouts, l)
		return describe(values, l)
	}
	values, isElement := strings.CutPrefix(text, "element=")
	if !isElement {
		return describe(text, s)
	}
	pairs, err := avutil.ParsePairs(values, "=", ":")
	if err != nil {
		return err
	}
	element := -1
	others := pairs[:0]
	for _, pair := range pairs {
		if pair[0] != "stg" {
			others = append(others, pair)
		} else if element, err = index(pair[1], len(groups)); err != nil {
			return err
		}
	}
	if element < 0 {
		return errors.New("the key stg is necessary")
	}
	if _, isAudio := groups[element].Parameters.(*iamf.AudioElement); !isAudio {
		return fmt.Errorf("the group %s is not an audio element", strconv.Itoa(element))
	}
	e := iamf.NewSubmixElement(uint32(groups[element].Code))
	e.Gain = iamf.NewParameter(iamf.ParameterMixGain, 0)
	s.Elements = append(s.Elements, e)
	return describePairs(others, e)
}

// copyParameters copies the relation between the streams of a group in the input.
//
// Parameters:
//   - source: the relation.
func (f *outputFile) copyParameters(source avformat.GroupParameters) (avformat.GroupParameters, error) {
	switch source := source.(type) {
	case *iamf.AudioElement:
		e := *source
		e.Demixing = copyParameter(source.Demixing, iamf.ParameterDemixing, 1)
		e.ReconGain = copyParameter(source.ReconGain, iamf.ParameterReconGain, 1)
		return &e, nil
	case *iamf.MixPresentation:
		m := *source
		m.Submixes = nil
		for _, from := range source.Submixes {
			s := *from
			s.Output = copyParameter(from.Output, iamf.ParameterMixGain, 0)
			s.Elements = nil
			for _, element := range from.Elements {
				if !f.hasGroup(int64(element.Element)) {
					return nil, fmt.Errorf("the output does not have the audio element %d", element.Element)
				}
				e := *element
				e.Gain = copyParameter(element.Gain, iamf.ParameterMixGain, 0)
				s.Elements = append(s.Elements, &e)
			}
			m.Submixes = append(m.Submixes, &s)
		}
		return &m, nil
	case *avformat.LayeredVideo:
		v := *source
		return &v, nil
	case *avformat.TrackReference:
		t := *source
		return &t, nil
	}
	return nil, fmt.Errorf("Unsupported mapped group type %s", source.GroupName())
}

// hasGroup tells if the output has a group with a number.
//
// Parameters:
//   - code: the number of the group in the file.
func (f *outputFile) hasGroup(code int64) bool {
	for _, g := range f.out.Groups {
		if g.Code == code {
			return true
		}
	}
	return false
}

// copyParameter copies values that change with time.
//
// Parameters:
//   - source: the parameter, or nil for the usual values.
//   - kind: the purpose of the parameter.
//   - blocks: the number of the blocks in the result, zero or one.
func copyParameter(source *iamf.Parameter, kind iamf.ParameterKind, blocks int) *iamf.Parameter {
	p := iamf.NewParameter(kind, blocks)
	if source != nil {
		p.ID, p.Rate, p.Duration, p.ConstantDuration = source.ID, source.Rate, source.Duration, source.ConstantDuration
		copy(p.Blocks, source.Blocks)
	}
	return p
}
