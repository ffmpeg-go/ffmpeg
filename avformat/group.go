// Groups of streams
// Copyright (c) 2023 James Almer <jamrial@gmail.com>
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

// Ported to Go from libavformat/avformat.h and libavformat/options.c in FFmpeg 9.1.

package avformat

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// GroupParameters tells how the streams of a [StreamGroup] belong together. These types implement it: [TileGrid],
// [LayeredVideo] and [TrackReference].
type GroupParameters interface {
	// GroupName returns the name of the type of the group for people.
	GroupName() string
}

// StreamGroup is a set of streams that a program must combine to present one object, such as a picture in tiles.
type StreamGroup struct {
	Index       int   // The position in the list of groups.
	Code        int64 // The number that the file gives to the group.
	Parameters  GroupParameters
	Entries     []GroupEntry
	Metadata    avutil.Dict
	Disposition Disposition
	SideData    avcodec.SideDataList
}

// GroupEntry is a part of a [StreamGroup]: a stream or a different group. One of the fields is nil.
type GroupEntry struct {
	Stream *Stream
	Group  *StreamGroup
}

// Tile is one part of a picture in a [TileGrid].
type Tile struct {
	Entry                int // The position of the stream in the entries of the group.
	Horizontal, Vertical int // The position of the left top corner on the canvas.
}

// TileGrid describes a picture that consists of parts. Each part is a stream.
type TileGrid struct {
	CodedWidth, CodedHeight int // The size of the canvas, on which a program puts the tiles.
	Tiles                   []Tile
	Background              [4]uint8 // The color of the canvas where there is no tile: red, green, blue and alpha.

	// The program shows this part of the canvas.
	HorizontalOffset, VerticalOffset int
	Width, Height                    int

	SideData avcodec.SideDataList
}

// GroupName implements [GroupParameters].
func (*TileGrid) GroupName() string { return "Tile Grid" }

// LayerKind is the purpose of the second stream in [LayeredVideo].
type LayerKind int

// These are the purposes.
const (
	LayerLCEVC       LayerKind = iota // It adds details to the first stream.
	LayerDolbyVision                  // It is the enhancement layer of Dolby Vision.
	LayerGainMap                      // It changes the brightness of the first stream for a different display.
	LayerAlpha                        // It is the alpha channel of the first stream.
)

// LayeredVideo describes a video that consists of a base stream and a stream that adds information.
type LayeredVideo struct {
	Kind          LayerKind
	Enhancement   int // The position of the second stream in the entries of the group.
	Width, Height int // The size of the result.
}

// GroupName implements [GroupParameters].
func (v *LayeredVideo) GroupName() string {
	return [...]string{
		LayerLCEVC:       "LCEVC (Split video and enhancement)",
		LayerDolbyVision: "Dolby Vision (Split base and enhancement layer)",
		LayerGainMap:     "Gain Map (Split base rendition and gain map)",
		LayerAlpha:       "Alpha (Split color and alpha channels)",
	}[v.Kind]
}

// TrackReference describes some streams to which a metadata stream applies.
type TrackReference struct {
	Metadata int // The position of the metadata stream in the entries of the group.
}

// GroupName implements [GroupParameters].
func (*TrackReference) GroupName() string { return "Track Reference" }

// AddGroup adds an empty group of streams.
//
// Parameters:
//   - code: the number that the file gives to the group.
//   - parameters: the relation between the streams.
func (c *Contents) AddGroup(code int64, parameters GroupParameters) *StreamGroup {
	g := &StreamGroup{Index: len(c.Groups), Code: code, Parameters: parameters}
	c.Groups = append(c.Groups, g)
	return g
}

// AddStreams adds streams to the group. It ignores the streams that the group already contains.
//
// Parameters:
//   - streams: the streams.
func (g *StreamGroup) AddStreams(streams ...*Stream) {
	for _, s := range streams {
		g.Add(s)
	}
}

// Add adds a stream to the group, and returns the position of its entry. If the group already contains the stream, the function
// only returns the position.
//
// Parameters:
//   - s: the stream.
func (g *StreamGroup) Add(s *Stream) int {
	entry := GroupEntry{Stream: s}
	i := slices.Index(g.Entries, entry)
	if i < 0 {
		i = len(g.Entries)
		g.Entries = append(g.Entries, entry)
	}
	return i
}

// AddGroups adds other groups to the group. It ignores the groups that the group already contains.
//
// Parameters:
//   - groups: the other groups.
func (g *StreamGroup) AddGroups(groups ...*StreamGroup) {
	for _, other := range groups {
		if !slices.Contains(g.Entries, GroupEntry{Group: other}) {
			g.Entries = append(g.Entries, GroupEntry{Group: other})
		}
	}
}

// Streams returns the positions in the file of the streams that the group contains directly.
func (g *StreamGroup) Streams() []int {
	var streams []int
	for _, e := range g.Entries {
		if e.Stream != nil {
			streams = append(streams, e.Stream.Index)
		}
	}
	return streams
}

// completeGroups gives a size to the groups for which the file has no size.
func (in *Input) completeGroups() {
	for _, g := range in.Groups {
		v, layered := g.Parameters.(*LayeredVideo)
		if !layered || v.Width != 0 && v.Height != 0 {
			continue
		}
		var source *Stream
		switch {
		case v.Kind == LayerLCEVC && v.Enhancement < len(g.Entries):
			source = g.Entries[v.Enhancement].Stream
		case v.Kind == LayerGainMap && len(g.Entries) == 2 && v.Enhancement < 2:
			source = g.Entries[1-v.Enhancement].Stream // A gain map has the size of the picture that it changes.
		}
		if source != nil {
			v.Width, v.Height = source.Width, source.Height
		}
	}
}
