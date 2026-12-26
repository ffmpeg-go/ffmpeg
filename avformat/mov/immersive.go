// Immersive audio in MP4 files
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste dot coudurier at gmail dot com>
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
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/iamf"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// immersiveTrack is the part of a track with immersive audio. Each sample of such a track contains packets of several streams.
type immersiveTrack struct {
	iamf.PacketReader
	streams []*avformat.Stream // The streams of the track. The first one is the stream of the track.
}

// readImmersive reads the description of immersive audio, and adds the streams and the groups.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readImmersive(a atom) error {
	t := d.described()
	if t == nil {
		return nil
	}
	if a.size < 5 {
		return damaged("the description of the immersive audio is too short")
	}
	if version := d.r.Byte(); version != 1 {
		return damaged("the version %d of the immersive audio is not 1", version)
	}
	size := d.r.LEB128()
	if size == 0 || size > math.MaxInt32 {
		return damaged("the size of the description of the immersive audio is not correct")
	}
	s := t.stream
	if len(s.Extradata) != 0 {
		d.warn("ignoring iacb")
		return nil
	}
	description, err := d.bytes(int64(size))
	if err != nil {
		return err
	}
	t.immersive = &immersiveTrack{PacketReader: iamf.PacketReader{Sequence: iamf.Sequence{Warn: d.in.Warn}}}
	r := avformat.NewMemoryReader(description)
	if err := t.immersive.ReadDescriptors(r, len(description)); err != nil {
		return err
	}
	metadata, disposition := s.Metadata, s.Disposition
	s.Metadata = avutil.Dict{}
	t.immersive.AddGroups(&d.in.Contents, func(p iamf.Part) *avformat.Stream {
		stream := s
		if p.First {
			if !p.Alone {
				disposition &^= avformat.DispositionDefault
			}
		} else {
			stream = d.in.AddStream(avcodec.Parameters{}, avutil.Rational{})
		}
		stream.Parameters, stream.Code, stream.Disposition = p.Parameters, p.Code, disposition
		if p.Scene || !p.First {
			stream.Disposition |= avformat.DispositionDependent
		}
		if !p.First && p.Alone {
			stream.Disposition &^= avformat.DispositionDefault
		}
		t.immersive.streams = append(t.immersive.streams, stream)
		return stream
	}, &metadata)
	return nil
}

// shareIndex gives the times and the index of the first stream to the other streams of the track.
func (m *immersiveTrack) shareIndex() {
	for i, s := range m.streams {
		s.BitRate = 0
		if first := m.streams[0]; i > 0 {
			s.TimeBase, s.WrapBits, s.Start, s.Duration, s.Frames = first.TimeBase, first.WrapBits, first.Start, first.Duration, first.Frames
			s.Discard, s.Entries = first.Discard, first.Entries
		}
	}
}

// readSample reads the packets of a sample. The program gets them before the next sample.
//
// Parameters:
//   - t: the track.
//   - p: a packet with the times and the flags of the sample.
//   - size: the number of bytes in the file.
func (d *demuxer) readSample(t *track, p *avcodec.Packet, size int) error {
	end := t.reader.Tell() + int64(size)
	for {
		part := &avcodec.Packet{}
		found, err := t.immersive.ReadPacket(d.in, t.reader, int(end-t.reader.Tell()), part)
		if err != nil {
			part.Release()
			return err
		}
		if !found {
			return avformat.ErrAgain
		}
		if part.Discard {
			part.Release()
			continue
		}
		part.PTS, part.DTS, part.Duration, part.Position = p.PTS, p.DTS, p.Duration, p.Position
		part.Key, part.Discard, part.Disposable = part.Key || p.Key, p.Discard, p.Disposable
		d.in.QueuePacket(part)
	}
}

// separateCodes changes the numbers of the streams of immersive audio if they are the same as the numbers of other tracks.
func (d *demuxer) separateCodes() {
	highest, lowest := 0, math.MaxInt32
	for _, t := range d.tracks {
		if t.immersive == nil {
			highest = max(highest, t.stream.Code)
			continue
		}
		for _, s := range t.immersive.streams {
			lowest = min(lowest, s.Code)
		}
	}
	if highest < lowest {
		return
	}
	if lowest == 0 {
		highest++
	}
	if highest <= 1 {
		return
	}
	for _, t := range d.tracks {
		if t.immersive == nil {
			continue
		}
		t.immersive.Offset = highest
		for _, s := range t.immersive.streams {
			s.Code += highest
		}
	}
}

// skipSamples sets the number of samples that a decoder must remove from the start of all streams of the track.
//
// Parameters:
//   - count: the number of samples.
func (t *track) skipSamples(count int) {
	for _, s := range t.streams() {
		s.SkipSamples(count)
	}
}

// streams returns all streams of the track.
func (t *track) streams() []*avformat.Stream {
	if t.immersive != nil {
		return t.immersive.streams
	}
	return []*avformat.Stream{t.stream}
}

// trackOf returns the track of a stream.
//
// Parameters:
//   - s: the stream.
func (d *demuxer) trackOf(s *avformat.Stream) *track {
	i := slices.IndexFunc(d.tracks, func(t *track) bool { return slices.Contains(t.streams(), s) })
	return d.tracks[i]
}
