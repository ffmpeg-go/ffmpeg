// APV files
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

// Ported to Go from libavformat/apvdec.c and libavformat/apvenc.c in FFmpeg 9.1.

package elementary

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/apv"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	leastAPVAccess = 24      // The number of bytes in the smallest access unit.
	mostAPVAccess  = 1 << 26 // FFmpeg has this limit.
)

func init() {
	d := avformat.Descriptor{Name: "apv", LongName: "APV raw bitstream", Extensions: []string{"apv"}}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, VideoCodec: avcodec.APV, OnlyUsualCodecs: true, OneStreamPerType: true, NoTimestamps: true,
		New: func(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
			return &apvMuxer{avformat.RawMuxer{Out: out}}, options.Err()
		},
	})
	d.Options = []string{"framerate"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: d, Probe: probeAPV, GenericIndex: true, NoTimestamps: true, Open: openAPV,
	})
}

// hasAPVStart tells if data starts with the size of an access unit, the signature, and the size of a unit with a frame.
//
// Parameters:
//   - data: the start of the file. It has 12 bytes or more.
func hasAPVStart(data []byte) bool {
	const leastUnit = 16
	order := binary.BigEndian
	return order.Uint32(data) >= leastAPVAccess && order.Uint32(data[4:]) == apv.Signature && order.Uint32(data[8:]) >= leastUnit
}

// probeAPV examines the start of a file.
//
// Parameters:
//   - data: the start of the file.
func probeAPV(data []byte) int {
	if len(data) < 28 || !hasAPVStart(data) || !hasAPVFrame(data[12:]) {
		return 0
	}
	return avformat.ProbeScoreMax
}

// hasAPVFrame tells if the first unit of a file starts with the correct header of a frame.
//
// Parameters:
//   - data: the unit.
func hasAPVFrame(data []byte) bool {
	const mostSize = 65536
	r := bitio.NewReader(data)
	kind := int(r.Bits(8))
	r.Skip(16)
	isCorrect := r.Bits(8) == 0
	if kind == apv.UnitInformation {
		isCorrect = isCorrect && r.Bits(16) > 0
		kind = int(r.Bits(8))
		r.Skip(16)
		isCorrect = isCorrect && apv.IsFrame(kind) && r.Bits(8) == 0
	} else {
		isCorrect = isCorrect && kind == apv.UnitPrimaryFrame
	}
	r.Skip(2*8 + 5) // The profile, the level, and a part of the next byte.
	isCorrect = r.Bits(3) == 0 && isCorrect
	for range 2 { // The width and the height.
		size := r.Bits(24)
		isCorrect = isCorrect && size > 0 && size <= mostSize
	}
	r.Skip(4)
	extraDepth := r.Bits(4)
	r.Skip(8)
	return isCorrect && extraDepth <= 8 && extraDepth%2 == 0 && r.Bits(8) == 0
}

// apvDemuxer reads a file. Before each access unit is its size, in 4 bytes.
type apvDemuxer struct{ in *avformat.Input }

// openAPV examines the start of a file and makes a demuxer.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func openAPV(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	const startSize = 12
	rate := avutil.Option(options, "framerate", avutil.Rational{Num: 30, Den: 1}, avutil.ParseFrameRate)
	if start := in.Reader.Peek(startSize); len(start) < startSize || !hasAPVStart(start) {
		return nil, fmt.Errorf("the file does not start with an APV access unit: %w", avutil.ErrInvalidData)
	}
	s := in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.APV}, rate.Inverse())
	s.AverageRate, s.Parsing = rate, avformat.ParseHeaders
	return &apvDemuxer{in}, options.Err()
}

// ReadPacket implements [avformat.Demuxer].
func (d *apvDemuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	size := r.Uint32(binary.BigEndian)
	switch {
	case r.Err() != nil:
		return r.Err()
	case size == 0 && r.EOF():
		return io.EOF
	case size < leastAPVAccess || size > mostAPVAccess:
		return fmt.Errorf("the size of an APV access unit is %d: %w", size, avutil.ErrInvalidData)
	}
	if err := r.ReadPacket(p, int(size)); err != nil {
		return err
	}
	p.Position -= 4
	p.Key = true
	if len(p.Data) < 4 || binary.BigEndian.Uint32(p.Data) != apv.Signature {
		return fmt.Errorf("an APV access unit has no signature: %w", avutil.ErrInvalidData)
	}
	return nil
}

// apvMuxer writes a file.
type apvMuxer struct{ avformat.RawMuxer }

// WritePacket implements [avformat.Muxer].
func (m *apvMuxer) WritePacket(p *avcodec.Packet) error {
	m.Out.Writer.Big32(uint32(len(p.Data)))
	return m.RawMuxer.WritePacket(p)
}
