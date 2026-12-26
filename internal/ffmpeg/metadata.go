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

// Ported to Go from fftools/ffmpeg_mux_init.c in FFmpeg 9.1.

package ffmpeg

import (
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
)

// staleKeys lists metadata that is not true after the program encodes a stream again.
var staleKeys = []struct {
	key       string
	prefix    bool // Each key that starts with this text is stale.
	audioOnly bool // The key is stale only after a change to audio.
}{
	{key: "iTunPGAP", audioOnly: true},
	{key: "comment-iTunPGAP-eng", audioOnly: true},
	{key: "iTunSMPB", audioOnly: true},
	{key: "comment-iTunSMPB-eng", audioOnly: true},
	{key: "gapless_playback", audioOnly: true},
	{key: "iTunNORM", audioOnly: true},
	{key: "comment-iTunNORM-eng", audioOnly: true},
	{key: "encoded_by"},
	{key: "encoding_tool"},
	{key: "vendor_id"},
	{key: "BPS", prefix: true},
	{key: "DURATION", prefix: true},
	{key: "NUMBER_OF_BYTES", prefix: true},
	{key: "NUMBER_OF_FRAMES", prefix: true},
	{key: "_STATISTICS_TAGS", prefix: true},
	{key: "_STATISTICS_WRITING_APP", prefix: true},
	{key: "_STATISTICS_WRITING_DATE_UTC", prefix: true},
}

// fileKeys lists metadata that is true only for the original file.
var fileKeys = []string{"creation_time", "company_name", "product_name", "product_version"}

// brandKeys lists metadata that describes the format of the original file. The muxer writes its own values.
var brandKeys = []string{"major_brand", "minor_version", "compatible_brands"}

// metadataTarget selects a part of a file that has metadata. The text after the first colon in "-metadata:s:a:0" is a target.
type metadataTarget struct {
	kind    byte                    // The value is 'g' for the file, 's' for streams, 'c' for a chapter, or 'p' for a program.
	given   bool                    // The text was not empty.
	index   int                     // The position of the chapter or the program.
	streams cmdutil.StreamSpecifier // The streams.
}

// parseMetadataTarget reads a target.
//
// Parameters:
//   - text: the text. If it is empty, the target is the file.
func parseMetadataTarget(text string) (metadataTarget, error) {
	if text == "" {
		return metadataTarget{kind: 'g'}, nil
	}
	t := metadataTarget{kind: text[0], given: true}
	first, rest, _ := strings.Cut(text, ":")
	var err error
	switch {
	case t.kind == 'g':
	case t.kind == 's' && first == "s":
		if t.streams, rest, err = cmdutil.ParseSpecifier(rest); err == nil && rest != "" {
			err = fmt.Errorf("Trailing garbage at the end of a stream specifier: %s", rest)
		}
	case (t.kind == 'c' || t.kind == 'p') && len(first) == 1:
		if rest != "" {
			var index int64
			index, _, err = cmdutil.LeadingNumber(rest)
			t.index = int(index)
		}
	case t.kind == 's':
		err = fmt.Errorf("Invalid metadata specifier %s.", text[1:])
	default:
		err = fmt.Errorf("Invalid metadata type %c.", t.kind)
	}
	return t, err
}

// find returns the metadata of the target.
//
// Parameters:
//   - file: the contents of the file.
func (t *metadataTarget) find(file *avformat.Contents) (found []*avutil.Dict, err error) {
	switch t.kind {
	case 's':
		for i, s := range file.Streams {
			if t.streams.Matches(file, i) {
				found = append(found, &s.Metadata)
			}
		}
		return found, nil
	case 'c':
		if t.index < 0 || t.index >= len(file.Chapters) {
			return nil, fmt.Errorf("Invalid chapter index %d in metadata specifier.", t.index)
		}
		return []*avutil.Dict{&file.Chapters[t.index].Metadata}, nil
	case 'p':
		if t.index < 0 || t.index >= len(file.Programs) {
			return nil, fmt.Errorf("Invalid program index %d in metadata specifier.", t.index)
		}
		return []*avutil.Dict{&file.Programs[t.index].Metadata}, nil
	}
	return []*avutil.Dict{&file.Metadata}, nil
}

// setMetadata copies the metadata and the chapters of the inputs and applies the changes of the user.
func (f *outputFile) setMetadata() error {
	manual, err := f.mapMetadata()
	if err != nil {
		return err
	}
	if err := f.copyChapters(!manual['c']); err != nil {
		return err
	}
	inputs := f.conversion.inputs
	if m := &f.out.Metadata; !manual['g'] && len(inputs) > 0 {
		m.Merge(&inputs[0].in.Metadata)
		if f.duration != unlimited {
			m.Delete("duration")
		}
		for _, key := range fileKeys {
			m.Delete(key)
		}
	}
	for _, stream := range f.streams {
		if s := stream.common(); s.source != nil && !manual['s'] {
			s.target.Metadata.Merge(&s.source.Metadata)
		}
	}
	f.removeStale(-1, &f.out.Metadata)
	for i, s := range f.out.Streams {
		f.removeStale(i, &s.Metadata)
	}
	if err := f.addGroups(); err != nil {
		return err
	}
	if err := f.addPrograms(); err != nil {
		return err
	}
	for _, tag := range f.options.optionSet["metadata"] {
		found, err := tag.target.find(&f.out.Contents)
		if err != nil {
			return err
		}
		key, value, _ := strings.Cut(tag.text, "=")
		for _, m := range found {
			if value == "" {
				m.Delete(key)
			} else {
				m.Set(key, value)
			}
		}
	}
	return nil
}

// mapMetadata applies the options -map_metadata.
//
// The result contains the types of targets for which the user made the selection. The usual copy is not correct for them.
func (f *outputFile) mapMetadata() (manual map[byte]bool, err error) {
	manual = map[byte]bool{}
	inputs := f.conversion.inputs
	for _, value := range f.options.optionSet["map_metadata"] {
		index, rest, err := cmdutil.LeadingNumber(value.text)
		if err != nil {
			index, rest = 0, value.text
		}
		if index >= int64(len(inputs)) {
			return nil, fmt.Errorf("Invalid input file index %d while processing metadata maps", index)
		}
		from, err := parseMetadataTarget(strings.TrimPrefix(rest, ":"))
		if err != nil {
			return nil, err
		}
		if manual[from.kind], manual[value.target.kind] = true, true; index < 0 {
			// A negative number selects no file.
			if !value.target.given {
				manual['s'], manual['c'] = true, true
			}
			continue
		}
		source, err := from.find(&inputs[index].in.Contents)
		if err != nil {
			return nil, err
		}
		if len(source) == 0 {
			return nil, fmt.Errorf("Stream specifier in %s does not match any streams.", value.text)
		}
		targets, err := value.target.find(&f.out.Contents)
		if err != nil {
			return nil, err
		}
		for _, m := range targets {
			m.Merge(source[0])
		}
	}
	return manual, nil
}

// copyChapters copies the chapters of an input. The option -map_chapters selects the input. If the user did not give it, the
// first input with chapters is the source.
//
// Parameters:
//   - withMetadata: true to copy also the metadata of the chapters.
func (f *outputFile) copyChapters(withMetadata bool) error {
	inputs := f.conversion.inputs
	index := f.options.integer("map_chapters", unlimited)
	if index == unlimited || index >= 1<<31-1 {
		index = int64(slices.IndexFunc(inputs, func(in *inputFile) bool { return len(in.in.Chapters) > 0 }))
	}
	if index >= int64(len(inputs)) {
		return fmt.Errorf("Invalid input file index %d in chapter mapping.", index)
	}
	if index < 0 {
		return nil
	}
	for _, from := range inputs[index].in.Chapters {
		offset := avutil.RescaleTime(orZero(f.start)-inputs[index].offset, avutil.Microseconds, from.TimeBase)
		length := int64(unlimited)
		if f.duration != unlimited {
			length = avutil.RescaleTime(f.duration, avutil.Microseconds, from.TimeBase)
		}
		if from.End < offset {
			continue
		}
		if length != unlimited && from.Start > length+offset {
			break
		}
		to := &avformat.Chapter{
			Code: from.Code, TimeBase: from.TimeBase, Start: max(0, from.Start-offset), End: min(length, from.End-offset),
		}
		if withMetadata {
			to.Metadata.Merge(&from.Metadata)
		}
		f.out.Chapters = append(f.out.Chapters, to)
	}
	return nil
}

// addPrograms makes the programs from the options -program. The value has the form "title=TEXT:program_num=N:st=N:st=N".
func (f *outputFile) addPrograms() error {
	for i, given := range f.options.optionSet["program"] {
		code := int64(i + 1)
		entries, err := avutil.ParsePairs(given.text, "=", ":")
		if err != nil {
			return fmt.Errorf("Error parsing program specification %s: %w", given.text, err)
		}
		for _, e := range entries {
			if e[0] == "program_num" {
				if code, _, err = cmdutil.LeadingNumber(e[1]); err != nil {
					return err
				}
			}
		}
		program := f.out.AddProgram(int(code))
		for _, e := range entries {
			switch key, value := e[0], e[1]; key {
			case "program_num":
			case "title":
				program.Metadata.Set("title", value)
			case "st":
				stream, _, err := cmdutil.LeadingNumber(value)
				if err != nil {
					return fmt.Errorf("the program %d has the stream %q, which is not a number", code, value)
				}
				if stream < 0 || stream >= int64(len(f.out.Streams)) {
					f.conversion.log.Print(cmdutil.LogError, "stream index %d is greater than stream count %d", stream, len(f.out.Streams))
					continue
				}
				f.out.AddToProgram(int(code), int(stream))
			default:
				return fmt.Errorf("Unknown program key %s.", key)
			}
		}
	}
	return nil
}

// encodes tells if the program encodes streams again.
//
// Parameters:
//   - stream: the position of the stream, or -1 for all streams.
//   - kind: the type of the streams, or avcodec.Unknown for audio and video.
func (f *outputFile) encodes(stream int, kind avcodec.MediaType) bool {
	return slices.ContainsFunc(f.streams, func(o outputStream) bool {
		s := o.common()
		isMedia := s.target.Type == avcodec.Audio || s.target.Type == avcodec.Video
		return !s.copied && isMedia && (stream < 0 || s.index == stream) && (kind == avcodec.Unknown || s.target.Type == kind)
	})
}

// keepsKey tells if the user wants to keep a tag that is usually not correct after the program encodes a stream again.
//
// Parameters:
//   - stream: the position of the stream, or -1 for the file.
//   - key: the key of the tag.
//   - family: the start of the key, which is also sufficient in the option -keep_metadata.
func (f *outputFile) keepsKey(stream int, key, family string) bool {
	// has tells if an option for the correct part of the file has one of the keys.
	has := func(option string, forAll bool, keys ...string) bool {
		return slices.ContainsFunc(f.options.optionSet[option], func(given givenOption) bool {
			matches := given.target.kind == 'g' && stream < 0 || !given.target.given && forAll
			if given.target.kind == 's' && stream >= 0 {
				matches = given.target.streams.Matches(&f.out.Contents, stream)
			}
			name, _, _ := strings.Cut(given.text, "=")
			return matches && slices.Contains(keys, name)
		})
	}
	return has("metadata", false, key) || has("keep_metadata", true, key, family)
}

// removeStale removes the metadata that describes the original encoder, if the program encodes a stream again. It also removes
// the metadata that describes the format of the original file. The order of the keys has an effect on the order of the
// metadata that stays.
//
// Parameters:
//   - stream: the position of the stream, or -1 for the file.
//   - m: the metadata of the stream or of the file.
func (f *outputFile) removeStale(stream int, m *avutil.Dict) {
	for _, stale := range staleKeys {
		kind := avcodec.Unknown
		if stale.audioOnly {
			kind = avcodec.Audio
		}
		if !f.encodes(stream, kind) {
			continue
		}
		// next returns the next key to remove.
		next := func() (string, bool) {
			for key := range m.All() {
				matches := key == stale.key || stale.prefix && strings.HasPrefix(key, stale.key)
				if matches && !f.keepsKey(stream, key, stale.key) {
					return key, true
				}
			}
			return "", false
		}
		for key, found := next(); found; key, found = next() {
			f.out.Warn(fmt.Sprintf("discarding metadata '%s' because the program encodes a stream again; use '-keep_metadata %s' to keep it", key, key))
			m.Delete(key)
		}
	}
	for _, key := range brandKeys {
		if _, found := m.GetExact(key); found && !f.keepsKey(stream, key, key) {
			m.Delete(key)
		}
	}
}

// setDispositions copies the dispositions of the inputs and applies the option -disposition. If the user did not give the
// option, the first stream of each type becomes the default stream.
func (f *outputFile) setDispositions() error {
	manual := false
	count, hasDefault := map[avcodec.MediaType]int{}, map[avcodec.MediaType]bool{}
	texts := make([]string, len(f.streams))
	for i, stream := range f.streams {
		// The picture that selected the options is not necessary now.
		s := stream.common()
		s.target.Disposition = 0
		if s.source != nil {
			s.target.Disposition = s.source.Disposition
		}
		count[s.target.Type]++
		hasDefault[s.target.Type] = hasDefault[s.target.Type] || s.target.Disposition&avformat.DispositionDefault != 0
		given := false
		texts[i], given = s.options.text("disposition")
		manual = manual || given
	}
	for i, stream := range f.streams {
		t := stream.common().target
		if manual {
			if _, given := stream.common().options.text("disposition"); given {
				disposition, err := avformat.ParseDisposition(texts[i], t.Disposition)
				if err != nil {
					return err
				}
				t.Disposition = disposition
			}
		} else if count[t.Type] > 1 && !hasDefault[t.Type] && !t.Attached() {
			t.Disposition |= avformat.DispositionDefault
			hasDefault[t.Type] = true
		}
	}
	return nil
}

// attachedFile is an output stream that is the contents of a file from the option -attach.
type attachedFile struct{ streamBase }

// advance implements [outputStream].
func (s *attachedFile) advance() error { return nil }

// flush implements [outputStream].
func (s *attachedFile) flush() error { return nil }

// attachFiles adds the files from the options -attach.
func (f *outputFile) attachFiles() error {
	for _, given := range f.options.optionSet["attach"] {
		data, err := os.ReadFile(strings.TrimPrefix(given.text, "file:"))
		if err == nil && len(data) == 0 {
			err = errors.New("the file is empty")
		}
		if err != nil {
			return fmt.Errorf("Could not open attachment file %s: %w", given.text, err)
		}
		target := f.out.AddStream(avcodec.Parameters{Type: avcodec.Attachment, Extradata: data}, avutil.Rational{})
		s := &attachedFile{streamBase{file: f, target: target, index: target.Index, most: unlimited, copied: true, ready: true, done: true}}
		if err := s.selectOptions(nil); err != nil {
			return err
		}
		if err := s.readOptions(); err != nil {
			return err
		}
		target.Metadata.Set("filename", path.Base(given.text))
		f.streams = append(f.streams, s)
	}
	return nil
}
