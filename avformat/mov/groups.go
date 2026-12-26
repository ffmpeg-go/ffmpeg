// Groups of tracks
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/mov.c in FFmpeg 9.1.

package mov

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
)

// addGroups makes the groups of streams from the references between the tracks.
func (d *demuxer) addGroups() error {
	for _, t := range d.tracks {
		for _, kind := range []string{"cdsc", "rndr"} {
			d.addDescribedGroup(t, t.links(kind))
		}
	}
	for _, t := range d.tracks {
		if t.stream.Tag == timecodeTag {
			d.addTimecodeGroup(t)
		}
	}
	for _, t := range d.tracks {
		if bases := t.links("sbas"); t.stream.ID == avcodec.LCEVC && len(bases) != 0 {
			layers := &avformat.LayeredVideo{Kind: avformat.LayerLCEVC, Width: t.stream.Width, Height: t.stream.Height}
			if err := d.addLayers(t, bases, layers); err != nil {
				return err
			}
		}
	}
	for _, t := range d.tracks {
		if bases := t.links("vdep"); len(bases) != 0 && t.enhancesDolbyVision() {
			if err := d.addLayers(t, bases, &avformat.LayeredVideo{Kind: avformat.LayerDolbyVision}); err != nil {
				return err
			}
		}
	}
	return nil
}

// referredStreams returns the streams to which a track refers.
//
// Parameters:
//   - t: the track.
//   - links: the numbers of the tracks from the file.
func (d *demuxer) referredStreams(t *track, links []uint32) (found []*avformat.Stream) {
	for _, other := range d.tracks {
		if other != t && slices.Contains(links, uint32(other.stream.Code)) {
			found = append(found, other.stream)
		}
	}
	return found
}

// addDescribedGroup makes a group from a metadata track and the track that it describes.
//
// Parameters:
//   - t: the metadata track.
//   - links: the numbers of the described tracks.
func (d *demuxer) addDescribedGroup(t *track, links []uint32) {
	if len(links) == 0 || len(d.tracks) <= 1 {
		return
	}
	described := d.referredStreams(t, links)
	if len(described) == 0 {
		d.warn("Failed to find referenced stream")
		return
	}
	g := d.in.AddGroup(int64(described[0].Code), &avformat.TrackReference{Metadata: 1})
	g.AddStreams(described[0], t.stream)
}

// addTimecodeGroup makes a group from a track with timecodes and the tracks that use it.
//
// Parameters:
//   - t: the track with the timecodes.
func (d *demuxer) addTimecodeGroup(t *track) {
	var users []*avformat.Stream
	for _, other := range d.tracks {
		if slices.Contains(other.links("tmcd"), uint32(t.stream.Code)) {
			users = append(users, other.stream)
		}
	}
	if len(users) != 0 {
		g := d.in.AddGroup(int64(t.stream.Code), nil)
		g.AddStreams(users...)
		g.AddStreams(t.stream)
		g.Parameters = &avformat.TrackReference{Metadata: len(g.Entries) - 1}
	}
}

// addLayers makes a group from a track that adds information to other tracks.
//
// Parameters:
//   - t: the track.
//   - links: the numbers of the other tracks.
//   - layers: the type of the group. If it has no size, it gets the size of the first of the other tracks.
func (d *demuxer) addLayers(t *track, links []uint32, layers *avformat.LayeredVideo) error {
	if len(d.tracks) <= 1 {
		return nil
	}
	bases := d.referredStreams(t, links)
	if len(bases) == 0 {
		if d.in.Detection&avformat.DetectExplode != 0 {
			return damaged("the base stream of the enhancement stream does not exist")
		}
		d.warn("Failed to find the base stream for the enhancement stream %d", t.stream.Index)
		return nil
	}
	if layers.Kind == avformat.LayerDolbyVision {
		bases = bases[:1]
		layers.Width, layers.Height = bases[0].Width, bases[0].Height
	}
	layers.Enhancement = len(bases)
	d.in.AddGroup(int64(t.stream.Code), layers).AddStreams(append(bases, t.stream)...)
	return nil
}

// enhancesDolbyVision tells if the track is the enhancement layer of Dolby Vision profile 7. The type of the reference between
// the tracks is not sufficient, because videos with depth or with many views also use it.
func (t *track) enhancesDolbyVision() bool {
	s := t.stream
	if s.ID != avcodec.HEVC || s.Tag != avformat.MakeTag("dvhe") && s.Tag != avformat.MakeTag("dvh1") {
		return false
	}
	data := s.SideData.Get(avcodec.SideDolbyVision)
	config, found := avcodec.UnpackSideData[avcodec.DolbyVision](data)
	return found && config.Profile == 7 && config.HasRPU != 0 && config.HasEnhancement != 0 && config.HasBase == 0
}
