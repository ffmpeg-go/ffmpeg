// Files with the image subtitles of Blu-ray
// Copyright (c) 2014 Petri Hintukainen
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

// Ported to Go from libavformat/supdec.c and libavformat/supenc.c in FFmpeg 9.1.

package elementary

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// supDescriptor describes the demuxer and the muxer.
var supDescriptor = avformat.Descriptor{
	Name: "sup", LongName: "raw HDMV Presentation Graphic Stream subtitles", Extensions: []string{"sup"},
}

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: supDescriptor, ContentTypes: []string{"application/x-pgs"}, Probe: probeSUP, GenericIndex: true,
		Open: func(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
			s := in.AddStream(avcodec.Parameters{Type: avcodec.Subtitle, ID: avcodec.PGSSubtitle}, avutil.Rational{})
			s.SetTimeBase(32, 1, 90000)
			return &supDemuxer{in.Reader}, nil
		},
	})
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: supDescriptor, SubtitleCodec: avcodec.PGSSubtitle, OneStreamPerType: true, OnlyUsualCodecs: true,
		VariableRate: true, EqualTimes: true,
		New: func(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
			out.Streams[0].SetTimeBase(32, 1, 90000)
			return &supMuxer{avformat.RawMuxer{Out: out}}, nil
		},
	})
}

const (
	supMark              = "PG"
	supHeaderSize        = 10 // The mark and the two times.
	supSegmentHeaderSize = 3  // The type and the size of a segment.
)

// probeSUP is the Probe function. It counts the segments.
//
// Parameters:
//   - start: the first bytes of the file.
func probeSUP(start []byte) int {
	const most = 10
	count := 0
	for ; count < most && len(start) >= supHeaderSize+supSegmentHeaderSize; count++ {
		if string(start[:len(supMark)]) != supMark {
			return 0
		}
		size := supHeaderSize + supSegmentHeaderSize + int(binary.BigEndian.Uint16(start[supHeaderSize+1:]))
		if len(start) < size {
			break
		}
		start = start[size:]
	}
	switch {
	case count == 0:
		return 0
	case count < 2:
		return avformat.ProbeScoreRetry / 2
	case count < 4:
		return avformat.ProbeScoreRetry
	case count < most:
		return avformat.ProbeScoreExtension
	}
	return avformat.ProbeScoreMax
}

// supDemuxer reads a file. Each packet has one segment.
type supDemuxer struct{ in *avformat.Reader }

// ReadPacket implements [avformat.Demuxer].
func (d *supDemuxer) ReadPacket(p *avcodec.Packet) error {
	start := d.in.Tell()
	if header := d.in.Next(len(supMark)); string(header) != supMark {
		if d.in.EOF() {
			return io.EOF
		}
		return fmt.Errorf("a segment has no mark: %w", avutil.ErrInvalidData)
	}
	p.PTS, p.DTS = int64(d.in.Big32()), int64(d.in.Big32())
	if p.DTS == 0 { // In many files, all packets have this value.
		p.DTS = avutil.NoTimestamp
	}
	p.Key = true
	if err := d.in.ReadPacket(p, supSegmentHeaderSize); err != nil {
		return err
	}
	p.Position = start
	if len(p.Data) < supSegmentHeaderSize {
		return nil
	}
	return d.in.AppendPacket(p, int(binary.BigEndian.Uint16(p.Data[1:])))
}

// supMuxer writes a file. A packet can have more than one segment.
type supMuxer struct{ avformat.RawMuxer }

// WritePacket implements [avformat.Muxer].
func (m *supMuxer) WritePacket(p *avcodec.Packet) error {
	// timeOf returns a time, or zero if it is not known.
	timeOf := func(time int64) uint32 {
		if time == avutil.NoTimestamp {
			return 0
		}
		return uint32(time)
	}
	data := p.Data
	for len(data) >= supSegmentHeaderSize {
		size := supSegmentHeaderSize + int(binary.BigEndian.Uint16(data[1:]))
		if size > len(data) {
			break
		}
		m.Out.Writer.WriteString(supMark)
		m.Out.Writer.Big32(timeOf(p.PTS))
		m.Out.Writer.Big32(timeOf(p.DTS))
		m.Out.Writer.Write(data[:size])
		data = data[size:]
	}
	if len(data) > 0 {
		return fmt.Errorf("a packet has %d bytes after its last segment: %w", len(data), avutil.ErrInvalidData)
	}
	return nil
}
