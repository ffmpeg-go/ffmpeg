// Groups of streams in the output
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

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil/iamf"
	"github.com/avsuite-go/ffmpeg/internal/textformat"
)

// showGroups writes the section for the groups of streams.
//
// Parameters:
//   - w: the output.
func (p *probe) showGroups(w *textformat.Writer) error {
	w.Begin("stream_groups")
	defer w.End()
	for _, g := range p.in.Groups {
		if err := p.showGroup(w, g); err != nil {
			return err
		}
	}
	return nil
}

// showGroupStart writes the fields that a group has in all places of the output.
//
// Parameters:
//   - w: the output.
//   - g: the group.
func (p *probe) showGroupStart(w *textformat.Writer, g *avformat.StreamGroup) {
	w.Integer("index", int64(g.Index))
	w.StringOr("id", fmt.Sprintf("0x%x", g.Code), p.in.Format.ShowCodes, "N/A")
	w.Integer("nb_streams", int64(len(g.Entries)))
	w.String("type", g.Parameters.GroupName())
}

// showGroup writes the section for one group.
//
// Parameters:
//   - w: the output.
//   - g: the group.
func (p *probe) showGroup(w *textformat.Writer, g *avformat.StreamGroup) error {
	w.Begin("stream_group")
	defer w.End()
	p.showGroupStart(w, g)
	if p.selection.section("stream_group_components") {
		w.Begin("stream_group_components")
		showGroupParameters(w, g.Parameters)
		w.End()
	}
	if p.selection.section("stream_group_disposition") {
		showDispositions(w, "stream_group_disposition", g.Disposition)
	}
	if p.selection.section("stream_group_tags") {
		if err := showTags(w, "stream_group_tags", &g.Metadata); err != nil {
			return err
		}
	}
	p.showSideData(w, "stream_group", groupSize(g), g.SideData)

	w.Begin("stream_group_stream_groups")
	for _, e := range g.Entries {
		if e.Group != nil {
			w.Begin("stream_group_stream_group")
			p.showGroupStart(w, e.Group)
			w.End()
		}
	}
	w.End()

	w.Begin("stream_group_streams")
	defer w.End()
	for _, e := range g.Entries {
		if e.Stream != nil && p.streams[e.Stream.Index].selected {
			if err := p.showStream(w, e.Stream.Index, "stream_group_stream"); err != nil {
				return err
			}
		}
	}
	return nil
}

// groupSize returns the size of the picture to which the side data of a group applies.
//
// Parameters:
//   - g: the group.
func groupSize(g *avformat.StreamGroup) *avcodec.Parameters {
	size := &avcodec.Parameters{}
	switch v := g.Parameters.(type) {
	case *avformat.TileGrid:
		size.Width, size.Height = v.Width, v.Height
	case *avformat.LayeredVideo:
		if v.Kind == avformat.LayerGainMap {
			size.Width, size.Height = v.Width, v.Height
		}
	}
	return size
}

// showGroupParameters writes the relation between the streams of a group. FFmpeg does not show it for all types.
//
// Parameters:
//   - w: the output.
//   - parameters: the relation.
func showGroupParameters(w *textformat.Writer, parameters avformat.GroupParameters) {
	switch v := parameters.(type) {
	case *iamf.AudioElement:
		showAudioElement(w, v)
	case *iamf.MixPresentation:
		showMixPresentation(w, v)
	case *avformat.TileGrid:
		w.BeginType("stream_group_component", v.GroupName())
		defer w.End()
		w.Integer("nb_tiles", int64(len(v.Tiles)))
		w.Integer("coded_width", int64(v.CodedWidth))
		w.Integer("coded_height", int64(v.CodedHeight))
		w.Integer("horizontal_offset", int64(v.HorizontalOffset))
		w.Integer("vertical_offset", int64(v.VerticalOffset))
		w.Integer("width", int64(v.Width))
		w.Integer("height", int64(v.Height))
		w.Begin("subcomponents")
		defer w.End()
		for _, t := range v.Tiles {
			w.BeginType("subcomponent", "tile_offset")
			w.Integer("stream_index", int64(t.Entry))
			w.Integer("tile_horizontal_offset", int64(t.Horizontal))
			w.Integer("tile_vertical_offset", int64(t.Vertical))
			w.End()
		}
	case *avformat.LayeredVideo:
		if v.Kind == avformat.LayerAlpha {
			return
		}
		w.BeginType("stream_group_component", v.GroupName())
		defer w.End()
		w.Integer("el_index", int64(v.Enhancement))
		w.Integer("width", int64(v.Width))
		w.Integer("height", int64(v.Height))
	}
}

// showGainMap writes the parameters of a gain map. As in FFmpeg, the types of the channels are different for a frame.
//
// Parameters:
//   - g: the parameters.
func (v sideDataView) showGainMap(g avcodec.GainMap) {
	w := v.w
	w.Integer("version", int64(g.Version))
	w.Integer("use_base_color_space", int64(g.BaseColors))
	v.rational("base_hdr_headroom", g.BaseRoom)
	v.rational("alternate_hdr_headroom", g.AlternateRoom)
	channels := []string{"Gain Map Channel", "Gain Map Channel", "Gain Map Channel"}
	switch {
	case v.prefix != "frame":
		w.Integer("nb_channels", int64(g.ChannelCount))
	case g.ChannelCount == 1:
		channels = []string{"RGB"}
	default:
		channels = []string{"R", "G", "B"}
	}
	w.Begin(v.prefix + "_side_data_components")
	defer w.End()
	for i, c := range g.Channels[:g.ChannelCount] {
		w.BeginType(v.prefix+"_side_data_component", channels[i])
		v.rational("gain_map_min", c.Min)
		v.rational("gain_map_max", c.Max)
		v.rational("gamma", c.Gamma)
		v.rational("base_offset", c.BaseOffset)
		v.rational("alternate_offset", c.AlternateOffset)
		w.End()
	}
}
