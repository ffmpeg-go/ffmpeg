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

package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/cmdutil"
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
var fileKeys = []string{
	"creation_time", "company_name", "product_name", "product_version",
	"major_brand", "minor_version", "compatible_brands",
}

// setMetadata copies the metadata of an input and applies the changes of the user.
func (f *outputFile) setMetadata() error {
	o, m := f.options, &f.out.Metadata
	if given := o.optionSet["map_metadata"]; len(given) > 0 {
		// The user selected the input files. A negative number selects no file.
		for _, value := range given {
			index, rest, err := cmdutil.LeadingNumber(value.text)
			if err != nil || rest != "" {
				return fmt.Errorf("option -map_metadata %s: %w", value.text, avutil.ErrUnsupported)
			}
			if index >= int64(len(f.conversion.inputs)) {
				return fmt.Errorf("Invalid input file index %d while processing metadata maps", index)
			}
			if index >= 0 {
				m.Merge(&f.conversion.inputs[index].in.Metadata)
			}
		}
	} else if len(f.conversion.inputs) > 0 {
		m.Merge(&f.conversion.inputs[0].in.Metadata)
		if f.duration != unlimited {
			m.Delete("duration")
		}
		for _, key := range fileKeys {
			m.Delete(key)
		}
	}
	f.removeStale(m)
	for _, tag := range o.optionSet["metadata"] {
		key, value, _ := strings.Cut(tag.text, "=")
		if value == "" {
			m.Delete(key)
		} else {
			m.Set(key, value)
		}
	}
	return nil
}

// removeStale removes the metadata that describes the original encoder, if the file has a stream that the program
// encodes again.
//
// Parameters:
//   - m: the metadata.
func (f *outputFile) removeStale(m *avutil.Dict) {
	encodes := func(kind avcodec.MediaType) bool {
		return slices.ContainsFunc(f.streams, func(stream outputStream) bool {
			s := stream.common()
			return !s.copied && (kind == avcodec.Unknown || s.parameters.Type == kind)
		})
	}
	if !encodes(avcodec.Unknown) {
		return
	}
	// has tells if an option has a value that starts with a key.
	has := func(option, key string) bool {
		return slices.ContainsFunc(f.options.optionSet[option], func(given givenOption) bool {
			name, _, _ := strings.Cut(given.text, "=")
			return name == key
		})
	}
	var remove []string
	for key := range m.All() {
		for _, stale := range staleKeys {
			matches := key == stale.key || stale.prefix && strings.HasPrefix(key, stale.key)
			if !matches || stale.audioOnly && !encodes(avcodec.Audio) {
				continue
			}
			if !has("metadata", key) && !has("keep_metadata", key) && !has("keep_metadata", stale.key) {
				remove = append(remove, key)
			}
			break
		}
	}
	for _, key := range remove {
		f.out.Warn(fmt.Sprintf("discarding metadata '%s' because the program encodes a stream again; use '-keep_metadata %s' to keep it", key, key))
		m.Delete(key)
	}
}
