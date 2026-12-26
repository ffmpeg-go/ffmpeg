// Groups of a base stream and an LCEVC stream in an input file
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

// Ported to Go from fftools/ffmpeg_demux.c in FFmpeg 9.1.

package ffmpeg

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/lcevc"
	"github.com/avsuite-go/ffmpeg/avformat"
)

// layers is a base stream and the LCEVC stream that adds details to it. The packets of the base stream get the data of the
// other stream.
type layers struct {
	base, enhancement *inputStream
	merger            *lcevc.Merger
}

// joinLayers finds the groups for which something needs the base stream.
func (f *inputFile) joinLayers() {
	for _, g := range f.in.Groups {
		v, ok := g.Parameters.(*avformat.LayeredVideo)
		if !ok || v.Kind != avformat.LayerLCEVC || len(g.Entries) != 2 {
			continue
		}
		enhancement, base := g.Entries[v.Enhancement].Stream, g.Entries[1-v.Enhancement].Stream
		if enhancement == nil || base == nil {
			continue
		}
		l := &layers{base: f.streams[base.Index], enhancement: f.streams[enhancement.Index]}
		if l.base.layers != nil || l.enhancement.layers != nil || !l.base.live() {
			continue
		}
		l.merger = lcevc.NewMerger(enhancement.Extradata, base.TimeBase, enhancement.TimeBase)
		l.base.layers, l.enhancement.layers = l, l
	}
}

// receive processes a packet of one of the two streams.
//
// Parameters:
//   - s: the stream.
//   - p: the packet.
func (l *layers) receive(s *inputStream, p *avcodec.Packet) error {
	if s == l.base {
		return l.merger.AddBase(p, l.base.process)
	}
	if err := l.merger.AddEnhancement(p, l.base.process); err != nil || !s.live() {
		return err
	}
	return s.process(p)
}

// endLayers sends the packets that still wait for the other stream of their group.
func (f *inputFile) endLayers() error {
	for _, s := range f.streams {
		if s.layers != nil && s == s.layers.base {
			if err := s.layers.merger.End(s.process); err != nil {
				return err
			}
		}
	}
	return nil
}
