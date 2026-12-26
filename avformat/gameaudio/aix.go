// Demuxer for AIX files, which contain several ADX streams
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

// Ported to Go from libavformat/aixdec.c in FFmpeg 9.1.

package gameaudio

import (
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "aix", LongName: "CRI AIX", Extensions: []string{"aix"}},
		GenericIndex: true, Probe: probeAIX, Open: openAIX,
	})
}

// aixHeader is the number of bytes at the start of a part of a stream.
const aixHeader = 8

// aix reads an AIX file.
type aix struct{ in *avformat.Input }

func probeAIX(start []byte) int {
	if h := head(start); h.Has(0, "AIXF") && h.Number(big, 8) == 0x01000014 && h.Number(big, 12) == 0x00000800 {
		return avformat.ProbeScoreMax
	}
	return 0
}

// openAIX reads the list of streams, and the header of ADX for each stream.
//
// Parameters:
//   - in: the input.
func openAIX(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	const segmentList, segmentSize = 0x20, 0x10
	r := in.Reader
	r.Skip(4)
	first := r.Big32() + 8
	r.Skip(16)
	segments := uint32(r.Big16())
	list := segmentList + segmentSize*segments + segmentSize
	if segments == 0 || list >= first {
		return nil, fmt.Errorf("the file has %d segments: %w", segments, avutil.ErrInvalidData)
	}
	r.SeekTo(int64(list))
	streams := int(r.Byte())
	if streams == 0 {
		return nil, fmt.Errorf("the file has no streams: %w", avutil.ErrInvalidData)
	}
	r.Skip(7)
	for range streams {
		p := avcodec.Parameters{Type: avcodec.Audio, ID: "adpcm_adx", SampleRate: int(int32(r.Big32()))}
		p.Layout.Channels = int(r.Byte())
		s := in.AddStream(p, avutil.Rational{Num: 1, Den: 90000})
		s.SetTimeBase(64, 1, int64(p.SampleRate))
		r.Skip(3)
	}
	r.SeekTo(int64(first))
	for _, s := range in.Streams {
		tag, size := r.Tag(), r.Big32()
		if tag != "AIXP" || size <= aixHeader {
			return nil, fmt.Errorf("the header of a stream is missing: %w", avutil.ErrInvalidData)
		}
		r.Skip(aixHeader)
		s.Extradata, _ = r.Bytes(int64(size) - aixHeader)
	}
	return &aix{in}, nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *aix) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	if r.EOF() {
		return io.EOF
	}
	position := r.Tell()
	tag, size := r.Tag(), r.Big32()
	if tag == "AIXE" { // The end of a segment. The subsequent segment starts with the headers of its streams.
		r.Skip(int64(size))
		for range d.in.Streams {
			if r.EOF() {
				return io.EOF
			}
			r.Skip(4)
			r.Skip(int64(r.Big32()))
		}
		position = r.Tell()
		tag, size = r.Tag(), r.Big32()
	}
	if tag != "AIXP" || size <= aixHeader {
		return fmt.Errorf("unknown part %q with %d bytes: %w", tag, size, avutil.ErrInvalidData)
	}
	stream, streams := int(r.Byte()), int(r.Byte())
	if streams != len(d.in.Streams) || stream >= streams {
		return fmt.Errorf("stream %d of %d: %w", stream, streams, avutil.ErrInvalidData)
	}
	duration, sequence := r.Big16(), int32(r.Big32())
	if size -= aixHeader; sequence < 0 {
		r.Skip(int64(size))
		return nil // As in FFmpeg, the packet is empty.
	}
	err := r.ReadPacket(p, int(int32(size)))
	p.Stream, p.Duration, p.Position = stream, int64(duration), position
	return err
}
