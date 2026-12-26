// Groups of streams in a program
// Copyright (c) 2002-2003 Fabrice Bellard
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

// Ported to Go from libavformat/mpegts.c in FFmpeg 9.1.

package mpegts

import (
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
)

// layerGroup is a video stream and a stream that adds information to it. The descriptors of both streams can come in any order.
type layerGroup struct {
	kind    avformat.LayerKind
	code    int
	base    int // The number of the packets of the base stream. The value is negative if the group has this stream.
	streams []*avformat.Stream
}

// layers returns the group with a type and a number, and adds it if it does not exist. The result is nil if there is no program,
// or if there are too many groups.
//
// Parameters:
//   - kind, code: the type and the number.
func (p *program) layers(kind avformat.LayerKind, code int) *layerGroup {
	if p == nil {
		return nil
	}
	i := slices.IndexFunc(p.groups, func(g *layerGroup) bool { return g.kind == kind && g.code == code })
	if i >= 0 {
		return p.groups[i]
	}
	if len(p.groups) == mostStreams {
		return nil
	}
	g := &layerGroup{kind: kind, code: code, base: -1}
	p.groups = append(p.groups, g)
	return g
}

// readEnhancement reads the number that connects an LCEVC stream with its base stream. The result is false if the data is not
// correct.
//
// Parameters:
//   - s: the LCEVC stream.
//   - f: the contents of the descriptor.
func (t *programTable) readEnhancement(s *avformat.Stream, f fields) bool {
	if t.program == nil {
		return true
	}
	if s.ID != avcodec.LCEVC {
		return false
	}
	g := t.program.layers(avformat.LayerLCEVC, f.byte())
	if g == nil {
		return false
	}
	// A group has only one enhancement stream.
	i := slices.IndexFunc(g.streams, func(s *avformat.Stream) bool { return s.ID == avcodec.LCEVC })
	if i >= 0 {
		g.streams[i] = s
	} else {
		g.streams = append(g.streams, s)
	}
	return true
}

// readLinkage reads the numbers that connect a stream with the LCEVC streams that enhance it. The result is false if the data is
// not correct.
//
// Parameters:
//   - s: the stream.
//   - f: the contents of the descriptor.
func (t *programTable) readLinkage(s *avformat.Stream, f fields) bool {
	if t.program == nil {
		return true
	}
	if s.ID == avcodec.LCEVC {
		return false
	}
	for range f.byte() {
		g := t.program.layers(avformat.LayerLCEVC, f.byte())
		if g == nil {
			return false
		}
		if !slices.Contains(g.streams, s) {
			g.streams = append(g.streams, s)
		}
	}
	return true
}

// addGroups makes the groups for the streams of the program. It keeps the groups that exist.
func (t *programTable) addGroups() {
	p, in := t.program, t.d.in
	if p == nil {
		return
	}
	p.findDiscLayers(t.registration)
	for _, g := range p.groups {
		if g.base >= 0 {
			for _, c := range p.streams {
				if c.stream != g.streams[0] && c.stream.Code == g.base {
					g.streams, g.base = []*avformat.Stream{c.stream, g.streams[0]}, -1
					break
				}
			}
		}
		exists := slices.ContainsFunc(in.Groups, func(old *avformat.StreamGroup) bool { return old.Code == int64(g.code) })
		if len(g.streams) < 2 || exists {
			continue
		}
		layers := &avformat.LayeredVideo{Kind: g.kind}
		if g.kind == avformat.LayerDolbyVision {
			layers.Enhancement = len(g.streams) - 1
			layers.Width, layers.Height = g.streams[0].Width, g.streams[0].Height
		} else {
			layers.Enhancement = max(0, slices.IndexFunc(g.streams, func(s *avformat.Stream) bool { return s.ID == avcodec.LCEVC }))
		}
		in.AddGroup(int64(g.code), layers).AddStreams(g.streams...)
	}
}

// findDiscLayers finds the two layers of Dolby Vision on a Blu-ray disc. Discs do not have the descriptor of Dolby Vision, but the
// numbers of the streams are always the same.
//
// Parameters:
//   - registration: the organization that defined the types of the streams.
func (p *program) findDiscLayers(registration uint32) {
	if registration != registrationDisc ||
		slices.ContainsFunc(p.groups, func(g *layerGroup) bool { return g.kind == avformat.LayerDolbyVision }) {
		return
	}
	var base, enhancement *avformat.Stream
	for _, c := range p.streams {
		switch {
		case c.stream.ID != avcodec.HEVC:
		case c.stream.Code == discVideo:
			base = c.stream
		case c.stream.Code == discEnhancement:
			enhancement = c.stream
		}
	}
	if base == nil || enhancement == nil {
		return
	}
	if g := p.layers(avformat.LayerDolbyVision, enhancement.Code); g != nil {
		g.streams = []*avformat.Stream{base, enhancement}
	}
}

// addLayers finds the streams that belong to a base stream with an LCEVC stream.
func (m *muxer) addLayers() error {
	for _, g := range m.out.Groups {
		layers, ok := g.Parameters.(*avformat.LayeredVideo)
		if !ok || layers.Kind != avformat.LayerLCEVC {
			continue
		}
		if len(g.Entries) != 2 || g.Entries[0].Stream == nil || g.Entries[1].Stream == nil {
			return fmt.Errorf("the LCEVC group %d does not have exactly two streams", g.Index)
		}
		for _, entry := range g.Entries {
			s := m.streams[entry.Stream.Index]
			s.enhancements = append(s.enhancements, g.Entries[layers.Enhancement].Stream)
		}
	}
	return nil
}

// describeLayers returns the descriptor that connects a base stream with its LCEVC streams. It is empty if the stream is in no
// group.
//
// Parameters:
//   - s: the stream.
func describeLayers(s *muxStream) []byte {
	if len(s.enhancements) == 0 {
		return nil
	}
	if s.ID != avcodec.LCEVC {
		contents := []byte{extensionLCEVCLinkage, byte(len(s.enhancements))}
		for _, enhancement := range s.enhancements {
			contents = append(contents, byte(enhancement.Code))
		}
		return appendDescriptor(nil, descriptorExtension, contents)
	}
	const unknownColors = 3 << 6 // The stream does not tell if it has a large range of brightness and colors.
	format := isom.ParseLCEVC(s.Extradata)
	flags := format.Sublevel << 6
	for i, set := range []bool{format.HasPlanes, format.HasFields, format.IsBottom} {
		if set {
			flags |= 1 << (5 - i)
		}
	}
	return appendDescriptor(nil, descriptorExtension,
		[]byte{extensionLCEVC, byte(s.Code), format.Profile<<4 | format.Level, flags, unknownColors})
}
