// Muxer for immersive audio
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

// Ported to Go from libavformat/iamfenc.c in FFmpeg 9.1.

package iamf

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/iamf"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "iamf", LongName: longName, Extensions: []string{"iamf"}},
		AudioCodec: avcodec.Opus, Tags: avformat.TagTables{Tags}, GlobalHeader: true, FixedFrameSize: true, NoTimestamps: true, New: newMuxer,
	})
}

// muxer writes files that contain only immersive audio.
type muxer struct {
	out      *avformat.Output
	sequence Sequence
	start    int64 // The position of the descriptions.
	changed  bool  // The program must write the descriptions again at the end.
}

// newMuxer implements the function New of the descriptor.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	if err := options.Err(); err != nil {
		return nil, err
	}
	m := &muxer{out: out, sequence: Sequence{Warn: out.Warn}}
	for i, s := range out.Streams {
		switch {
		case s.Type != avcodec.Audio || !slices.ContainsFunc(Tags, func(t avformat.CodecTag) bool { return t.Tag == s.Tag }):
			return nil, damaged("the format does not support the codec %s", s.ID)
		case s.Layout.Channels > 2:
			return nil, damaged("the stream %d has more than two channels", i)
		case slices.ContainsFunc(out.Streams[:i], func(other *avformat.Stream) bool { return other.Code == s.Code }):
			return nil, damaged("two streams have the number %d", s.Code)
		}
	}
	return m, m.sequence.AddOutputGroups(out.Groups)
}

// AddOutputGroups adds all groups of a file that the program writes. There must be one or two audio elements, and a mix
// presentation.
//
// Parameters:
//   - groups: the groups. The function ignores the groups for a different purpose.
func (s *Sequence) AddOutputGroups(groups []*avformat.StreamGroup) error {
	for _, g := range groups {
		if e, isElement := g.Parameters.(*iamf.AudioElement); isElement {
			if err := s.AddElement(g, e); err != nil {
				return err
			}
		}
	}
	for _, g := range groups {
		if p, isPresentation := g.Parameters.(*iamf.MixPresentation); isPresentation {
			if err := s.AddPresentation(g, p); err != nil {
				return err
			}
		}
	}
	if len(s.elements) == 0 || len(s.elements) > 2 || len(s.presentations) == 0 {
		return damaged("one or two audio elements and a minimum of one mix presentation are necessary")
	}
	return nil
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	m.start = m.out.Writer.Tell()
	return m.sequence.WriteDescriptors(m.out.Writer)
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	s, w := m.out.Streams[p.Stream], m.out.Writer
	if p.Stream == 0 {
		if err := m.sequence.WriteParameters(w, p); err != nil {
			return err
		}
	}
	if len(p.Data) == 0 {
		m.changed = true
		return m.sequence.SetConfig(uint32(s.Code), p.SideData.Get(avcodec.SideNewExtradata))
	}
	return m.sequence.WriteFrame(w, uint32(s.Code), s.TimeBase, p)
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	w := m.out.Writer
	if !m.changed || !w.Seekable() {
		return nil
	}
	end := w.Tell()
	w.SeekTo(m.start)
	if err := m.sequence.WriteDescriptors(w); err != nil {
		return err
	}
	w.SeekTo(end)
	return nil
}
