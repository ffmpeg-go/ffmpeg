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
	"slices"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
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

// setMetadata copies the metadata of the input and applies the changes of the user.
func (c *conversion) setMetadata() {
	o := c.command.output
	m := &c.out.Metadata
	if !o.dropInput {
		m.Merge(&c.in.Metadata)
		if length, _ := o.length(); length != unlimited {
			m.Delete("duration")
		}
		for _, key := range fileKeys {
			m.Delete(key)
		}
		if c.encoder != nil {
			c.removeStale(m)
		}
	}
	for _, tag := range o.metadata {
		if tag[1] == "" {
			m.Delete(tag[0])
		} else {
			m.Set(tag[0], tag[1])
		}
	}
}

// removeStale removes the metadata that describes the original encoder.
//
// Parameters:
//   - m: the metadata.
func (c *conversion) removeStale(m *avutil.Dict) {
	o := c.command.output
	var remove []string
	for key := range m.All() {
		isSet := slices.ContainsFunc(o.metadata, func(tag [2]string) bool { return tag[0] == key })
		for _, stale := range staleKeys {
			matches := key == stale.key || stale.prefix && strings.HasPrefix(key, stale.key)
			if !matches || stale.audioOnly && c.source.Type != avcodec.Audio {
				continue
			}
			if !isSet && !slices.Contains(o.keep, key) && !slices.Contains(o.keep, stale.key) {
				remove = append(remove, key)
			}
			break
		}
	}
	for _, key := range remove {
		c.log.print(logWarning, "%s: discarding metadata '%s' because the program encodes a stream again; use '-keep_metadata %s' to keep it", o.path, key, key)
		m.Delete(key)
	}
}
