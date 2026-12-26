// Demuxer for immersive audio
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

// Ported to Go from libavformat/iamfdec.c in FFmpeg 9.1.

package iamf

import (
	"bytes"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const longName = "Raw Immersive Audio Model and Formats"

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "iamf", LongName: longName, Extensions: []string{"iamf"}},
		Probe:      probe, GenericIndex: true, NoByteSeek: true, NoTimestamps: true, ShowCodes: true, Open: open,
	})
}

// probe examines the start of a file.
//
// Parameters:
//   - start: the first bytes.
func probe(start []byte) int {
	found := false // The data contains the header of a sequence.
	for {
		u, err := parseUnit(start)
		if err != nil {
			return 0
		}
		contents := start[min(u.start, len(start)):]
		switch {
		case u.kind == unitSequence:
			found = bytes.HasPrefix(contents, []byte("iamf"))
		case u.kind.isFrame() && found:
			return avformat.ProbeScoreExtension + 1
		case u.kind > unitTemporalDelimiter:
			return 0
		}
		if !found {
			return 0
		}
		start = contents[min(u.size, len(contents)):]
	}
}

// demuxer reads files that contain only immersive audio.
type demuxer struct {
	in *avformat.Input
	PacketReader
}

// open implements the function Open of the descriptor.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{in: in, PacketReader: PacketReader{Sequence: Sequence{Warn: in.Warn}}}
	if err := options.Err(); err != nil {
		return nil, err
	}
	if err := d.ReadDescriptors(in.Reader, noLimit); err != nil {
		return nil, err
	}
	d.AddGroups(&in.Contents, func(p Part) *avformat.Stream {
		s := in.AddStream(p.Parameters, avutil.Rational{Num: 1, Den: p.Parameters.SampleRate})
		s.Code = p.Code
		if p.First && p.Alone {
			s.Disposition |= avformat.DispositionDefault
		} else if p.Dependent {
			s.Disposition |= avformat.DispositionDependent
		}
		return s
	}, &avutil.Dict{})
	if len(in.Streams) == 0 {
		return nil, damaged("there are no streams")
	}
	return d, nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	found, err := d.PacketReader.ReadPacket(d.in, d.in.Reader, noLimit, p)
	if err == nil && !found {
		return io.EOF
	}
	return err
}
