// The sections of the output of ffprobe
// Copyright (c) 2007-2010 Stefano Sabatini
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

// Ported to Go from fftools/ffprobe.c in FFmpeg 9.1.

package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/avsuite-go/ffmpeg/internal/textformat"
)

// sections contains all sections of FFmpeg, so that -sections and -show_entries operate in the same way. The port does
// not have the contents of some of them yet.
var sections = []textformat.Section{
	{Name: "chapters", Unique: "chapters", Flags: textformat.Array, Children: []string{"chapter"}},
	{Name: "chapter", Unique: "chapter", Children: []string{"chapter_tags"}},
	{Name: "tags", Unique: "chapter_tags", Element: "tag", Flags: textformat.VariableFields},
	{Name: "error", Unique: "error"},
	{Name: "format", Unique: "format", Children: []string{"format_tags"}},
	{Name: "tags", Unique: "format_tags", Element: "tag", Flags: textformat.VariableFields},
	{Name: "frames", Unique: "frames", Flags: textformat.Array, Children: []string{"frame", "subtitle"}},
	{Name: "frame", Unique: "frame", Children: []string{"frame_tags", "frame_side_data_list", "logs"}},
	{Name: "tags", Unique: "frame_tags", Element: "tag", Flags: textformat.VariableFields},
	{Name: "side_data_list", Unique: "frame_side_data_list", Element: "side_data", Flags: textformat.Array, Children: []string{"frame_side_data"}},
	{Name: "side_data", Unique: "frame_side_data", Element: "side_datum", Flags: textformat.VariableFields | textformat.HasType, Children: []string{"timecodes", "frame_side_data_components"}},
	{Name: "timecodes", Unique: "timecodes", Flags: textformat.Array, Children: []string{"timecode"}},
	{Name: "timecode", Unique: "timecode"},
	{Name: "components", Unique: "frame_side_data_components", Element: "component", Flags: textformat.Array, Children: []string{"frame_side_data_component"}},
	{Name: "component", Unique: "frame_side_data_component", Element: "component_entry", Flags: textformat.VariableFields | textformat.HasType, Children: []string{"frame_side_data_pieces"}},
	{Name: "pieces", Unique: "frame_side_data_pieces", Element: "piece", Flags: textformat.Array, Children: []string{"frame_side_data_piece"}},
	{Name: "piece", Unique: "frame_side_data_piece", Element: "piece_entry", Flags: textformat.VariableFields | textformat.HasType},
	{Name: "logs", Unique: "logs", Flags: textformat.Array, Children: []string{"log"}},
	{Name: "log", Unique: "log"},
	{Name: "library_versions", Unique: "library_versions", Flags: textformat.Array, Children: []string{"library_version"}},
	{Name: "library_version", Unique: "library_version"},
	{Name: "packets", Unique: "packets", Flags: textformat.Array, Children: []string{"packet"}},
	{Name: "packets_and_frames", Unique: "packets_and_frames", Flags: textformat.Array | textformat.NumberingByType, Children: []string{"packet"}},
	{Name: "packet", Unique: "packet", Children: []string{"packet_tags", "packet_side_data_list"}},
	{Name: "tags", Unique: "packet_tags", Element: "tag", Flags: textformat.VariableFields},
	{Name: "side_data_list", Unique: "packet_side_data_list", Element: "side_data", Flags: textformat.Array, Children: []string{"packet_side_data"}},
	{Name: "side_data", Unique: "packet_side_data", Element: "side_datum", Flags: textformat.VariableFields | textformat.HasType, Children: []string{"packet_side_data_components"}},
	{Name: "components", Unique: "packet_side_data_components", Element: "component", Flags: textformat.Array, Children: []string{"packet_side_data_component"}},
	{Name: "component", Unique: "packet_side_data_component", Element: "component_entry", Flags: textformat.VariableFields | textformat.HasType},
	{Name: "pixel_formats", Unique: "pixel_formats", Flags: textformat.Array, Children: []string{"pixel_format"}},
	{Name: "pixel_format", Unique: "pixel_format", Children: []string{"pixel_format_flags", "pixel_format_components"}},
	{Name: "flags", Unique: "pixel_format_flags"},
	{Name: "components", Unique: "pixel_format_components", Flags: textformat.Array, Children: []string{"component"}},
	{Name: "component", Unique: "component"},
	{Name: "disposition", Unique: "program_stream_disposition"},
	{Name: "tags", Unique: "program_stream_tags", Element: "tag", Flags: textformat.VariableFields},
	{Name: "side_data_list", Unique: "program_stream_side_data_list", Element: "side_data", Flags: textformat.Array, Children: []string{"program_stream_side_data"}},
	{Name: "side_data", Unique: "program_stream_side_data", Element: "side_datum", Flags: textformat.VariableFields | textformat.HasType, Children: []string{"program_stream_side_data_components"}},
	{Name: "components", Unique: "program_stream_side_data_components", Element: "component", Flags: textformat.Array, Children: []string{"program_stream_side_data_component"}},
	{Name: "component", Unique: "program_stream_side_data_component", Element: "component_entry", Flags: textformat.VariableFields | textformat.HasType},
	{Name: "program", Unique: "program", Children: []string{"program_tags", "program_streams"}},
	{Name: "streams", Unique: "program_streams", Flags: textformat.Array, Children: []string{"program_stream"}},
	{Name: "stream", Unique: "program_stream", Children: []string{"program_stream_disposition", "program_stream_tags", "program_stream_side_data_list"}},
	{Name: "tags", Unique: "program_tags", Element: "tag", Flags: textformat.VariableFields},
	{Name: "program_version", Unique: "program_version"},
	{Name: "programs", Unique: "programs", Flags: textformat.Array, Children: []string{"program"}},
	{Name: "disposition", Unique: "stream_group_stream_group_disposition"},
	{Name: "tags", Unique: "stream_group_stream_group_tags", Element: "tag", Flags: textformat.VariableFields},
	{Name: "disposition", Unique: "stream_group_stream_disposition"},
	{Name: "tags", Unique: "stream_group_stream_tags", Element: "tag", Flags: textformat.VariableFields},
	{Name: "side_data_list", Unique: "stream_group_stream_side_data_list", Element: "side_data", Flags: textformat.Array, Children: []string{"stream_group_stream_side_data"}},
	{Name: "side_data", Unique: "stream_group_stream_side_data", Element: "side_datum", Flags: textformat.VariableFields | textformat.HasType, Children: []string{"stream_group_stream_side_data_components"}},
	{Name: "components", Unique: "stream_group_stream_side_data_components", Element: "component", Flags: textformat.Array, Children: []string{"stream_group_stream_side_data_component"}},
	{Name: "component", Unique: "stream_group_stream_side_data_component", Element: "component_entry", Flags: textformat.VariableFields | textformat.HasType},
	{Name: "stream_group", Unique: "stream_group", Children: []string{"stream_group_tags", "stream_group_disposition", "stream_group_side_data_list", "stream_group_components", "stream_group_streams", "stream_group_stream_groups"}},
	{Name: "components", Unique: "stream_group_components", Element: "component", Flags: textformat.Array, Children: []string{"stream_group_component"}},
	{Name: "component", Unique: "stream_group_component", Element: "component_entry", Flags: textformat.VariableFields | textformat.HasType, Children: []string{"subcomponents"}},
	{Name: "subcomponents", Unique: "subcomponents", Element: "component", Flags: textformat.Array, Children: []string{"subcomponent"}},
	{Name: "subcomponent", Unique: "subcomponent", Element: "subcomponent_entry", Flags: textformat.VariableFields | textformat.HasType, Children: []string{"stream_group_pieces"}},
	{Name: "pieces", Unique: "stream_group_pieces", Element: "piece", Flags: textformat.Array, Children: []string{"stream_group_piece"}},
	{Name: "piece", Unique: "stream_group_piece", Element: "piece_entry", Flags: textformat.VariableFields | textformat.HasType, Children: []string{"subpieces"}},
	{Name: "subpieces", Unique: "subpieces", Element: "subpiece", Flags: textformat.Array, Children: []string{"subpiece"}},
	{Name: "subpiece", Unique: "subpiece", Element: "subpiece_entry", Flags: textformat.VariableFields | textformat.HasType, Children: []string{"blocks"}},
	{Name: "blocks", Unique: "blocks", Element: "block", Flags: textformat.Array, Children: []string{"block"}},
	{Name: "block", Unique: "block", Element: "block_entry", Flags: textformat.VariableFields | textformat.HasType},
	{Name: "side_data_list", Unique: "stream_group_side_data_list", Element: "side_data", Flags: textformat.Array, Children: []string{"stream_group_side_data"}},
	{Name: "side_data", Unique: "stream_group_side_data", Element: "side_datum", Flags: textformat.VariableFields | textformat.HasType, Children: []string{"stream_group_side_data_components"}},
	{Name: "components", Unique: "stream_group_side_data_components", Element: "component", Flags: textformat.Array, Children: []string{"stream_group_side_data_component"}},
	{Name: "component", Unique: "stream_group_side_data_component", Element: "component_entry", Flags: textformat.VariableFields | textformat.HasType},
	{Name: "streams", Unique: "stream_group_streams", Flags: textformat.Array, Children: []string{"stream_group_stream"}},
	{Name: "stream", Unique: "stream_group_stream", Children: []string{"stream_group_stream_disposition", "stream_group_stream_tags", "stream_group_stream_side_data_list"}},
	{Name: "stream_groups", Unique: "stream_group_stream_groups", Flags: textformat.Array, Children: []string{"stream_group_stream_group"}},
	{Name: "stream_group", Unique: "stream_group_stream_group", Children: []string{"stream_group_stream_group_disposition", "stream_group_stream_group_tags"}},
	{Name: "disposition", Unique: "stream_group_disposition"},
	{Name: "tags", Unique: "stream_group_tags", Element: "tag", Flags: textformat.VariableFields},
	{Name: "stream_groups", Unique: "stream_groups", Flags: textformat.Array, Children: []string{"stream_group"}},
	{Name: "root", Unique: "root", Flags: textformat.Wrapper, Children: []string{"chapters", "format", "frames", "programs", "stream_groups", "streams", "packets", "error", "program_version", "library_versions", "pixel_formats"}},
	{Name: "streams", Unique: "streams", Flags: textformat.Array, Children: []string{"stream"}},
	{Name: "stream", Unique: "stream", Children: []string{"stream_disposition", "stream_tags", "stream_side_data_list"}},
	{Name: "disposition", Unique: "stream_disposition"},
	{Name: "tags", Unique: "stream_tags", Element: "tag", Flags: textformat.VariableFields},
	{Name: "side_data_list", Unique: "stream_side_data_list", Element: "side_data", Flags: textformat.Array, Children: []string{"stream_side_data"}},
	{Name: "side_data", Unique: "stream_side_data", Element: "side_datum", Flags: textformat.VariableFields | textformat.HasType, Children: []string{"stream_side_data_components"}},
	{Name: "components", Unique: "stream_side_data_components", Element: "component", Flags: textformat.Array, Children: []string{"stream_side_data_component"}},
	{Name: "component", Unique: "stream_side_data_component", Element: "component_entry", Flags: textformat.VariableFields | textformat.HasType},
	{Name: "subtitle", Unique: "subtitle"},
}

// sectionByName contains the sections with their unique names.
var sectionByName = map[string]*textformat.Section{}

func init() {
	for i := range sections {
		sectionByName[sections[i].Unique] = &sections[i]
	}
}

// showSections writes the tree of the sections.
//
// Parameters:
//   - w: the output.
func showSections(w io.Writer) {
	fmt.Fprint(w, `Sections:
W... = Section is a wrapper (contains other sections, no local entries)
.A.. = Section contains an array of elements of the same type
..V. = Section may contain a variable number of fields with variable keys
...T = Section contain a unique type
FLAGS NAME/UNIQUE_NAME
----
`)
	showSection(w, sectionByName["root"], 0)
}

// showSection writes a section and the sections in it.
//
// Parameters:
//   - w: the output.
//   - s: the section.
//   - depth: the number of sections that contain it.
func showSection(w io.Writer, s *textformat.Section, depth int) {
	flags := []byte("WAVT")
	for i := range flags {
		if s.Flags&(1<<i) == 0 {
			flags[i] = '.'
		}
	}
	name := s.Name
	if s.Unique != s.Name {
		name += "/" + s.Unique
	}
	fmt.Fprintf(w, "%s%s  %s\n", flags, strings.Repeat(" ", max(4*depth, 1)), name)
	for _, child := range s.Children {
		showSection(w, sectionByName[child], depth+1)
	}
}

// selection contains the parts of the output that the user selected.
type selection map[*textformat.Section]*selectedSection

// selectedSection tells which fields of a section the user selected.
type selectedSection struct {
	all      bool            // All fields, and all sections in the section.
	explicit bool            // The user gave the unique name of the section, or of a section that contains it.
	fields   map[string]bool // The names have small letters.
}

// add selects fields of a section.
//
// Parameters:
//   - section: the section.
//   - fields: the names of the fields. If it is nil, the function selects all of them.
//   - explicit: refer to [selectedSection].
func (s selection) add(section *textformat.Section, fields []string, explicit bool) {
	selected := s[section]
	if selected == nil {
		selected = &selectedSection{fields: map[string]bool{}}
		s[section] = selected
	}
	selected.all = fields == nil
	selected.explicit = selected.explicit || explicit
	for _, field := range fields {
		selected.fields[strings.ToLower(field)] = true
	}
	if fields == nil {
		for _, child := range section.Children {
			s.add(sectionByName[child], nil, explicit)
		}
	}
}

// addAll selects sections and all their contents.
//
// Parameters:
//   - names: the unique names.
func (s selection) addAll(names ...string) {
	for _, name := range names {
		s.add(sectionByName[name], nil, true)
	}
}

// addNamed selects fields of all sections with a name.
//
// Parameters:
//   - name: the name, or the unique name.
//   - fields: refer to the function add.
func (s selection) addNamed(name string, fields []string) error {
	found := false
	for i := range sections {
		if section := &sections[i]; name == section.Name || name == section.Unique {
			s.add(section, fields, name == section.Unique)
			found = true
		}
	}
	if !found {
		return fmt.Errorf("No match for section '%s'", name)
	}
	return nil
}

// field tells if the user selected a field.
//
// Parameters:
//   - section: the section.
//   - key: the name of the field.
func (s selection) field(section *textformat.Section, key string) bool {
	selected := s[section]
	return selected != nil && (selected.all || selected.fields[strings.ToLower(key)])
}

// section tells if a section must be in the output.
//
// Parameters:
//   - name: the unique name.
func (s selection) section(name string) bool { return s.contains(sectionByName[name], false) }

// contains tells if the user selected something in a section.
//
// Parameters:
//   - section: the section.
//   - explicit: true if the selection must be explicit.
func (s selection) contains(section *textformat.Section, explicit bool) bool {
	// The name "stream" also selects the streams in programs. This alone must not show the programs.
	explicit = explicit || section.Unique == "program_streams" || section.Unique == "stream_group_streams"
	if selected := s[section]; selected != nil && (!explicit || selected.explicit) && (selected.all || len(selected.fields) > 0) {
		return true
	}
	for _, child := range section.Children {
		if s.contains(sectionByName[child], explicit) {
			return true
		}
	}
	return false
}
