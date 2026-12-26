// The demuxers and the muxers for MLP and TrueHD files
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

// Ported to Go from libavformat/mlpdec.c in FFmpeg 9.1.

package rawaudio

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the marks of the units with a full header. They are after the 4 bytes at the start of a unit.
const (
	syncMLP    = 0xF8726FBB
	syncTrueHD = 0xF8726FBA
)

// registerLossless adds the demuxer and the muxer for MLP or TrueHD.
//
// Parameters:
//   - name: the name of the format, which is also the codec.
//   - longName: the description.
//   - extension: the extension of the file names.
//   - sync: the mark of a unit with a full header.
func registerLossless(name, longName, extension string, sync uint32) {
	d := avformat.Descriptor{Name: name, LongName: longName, Extensions: []string{extension}}
	registerMuxer(d, avcodec.ID(name), avformat.NewRawMuxer)
	d.Options = raw.Options
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: d, GenericIndex: true, NoTimestamps: true,
		Probe: func(start []byte) int { return probeLossless(start, sync) },
		Open: func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
			return openLossless(in, options, avcodec.ID(name))
		},
	})
}

// probeLossless returns the score of a file. Many units must follow each other.
//
// Parameters:
//   - start: the start of the file.
//   - sync: the mark of a unit with a full header.
func probeLossless(start []byte, sync uint32) int {
	const enough = 100
	order := binary.BigEndian
	last, size := 0, 0 // The position of the last full header, and the size of the units after it.
	valid, others := 0, 0
	for i := 0; i+8 <= len(start); i++ {
		unit := int(order.Uint16(start[i:])&0xFFF) * 2
		if order.Uint32(start[i+4:]) == sync {
			if last+size == i {
				valid += 1 + others/8
			}
			last, size, others = i, unit, 0
		} else if i-last == size {
			others++
			size += unit
		}
	}
	if valid >= enough {
		return avformat.ProbeScoreMax
	}
	return 0
}

// openLossless makes a demuxer for MLP or TrueHD.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
//   - id: the codec.
func openLossless(in *avformat.Input, options *avutil.Options, id avcodec.ID) (avformat.Demuxer, error) {
	s := in.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: id}, avutil.Rational{Num: 1, Den: 90000})
	s.Start = 0
	const none = 0xF // The code if the stream has no sample rate.
	if b := in.Reader.Peek(10); len(b) == 10 {
		code := byte(none)
		switch uint32(b[7]) {
		case syncTrueHD & 0xFF:
			code = b[8] >> 4
		case syncMLP & 0xFF:
			code = b[9] >> 4
		}
		if code != none {
			rate := int64(48000)
			if code&8 != 0 {
				rate = 44100
			}
			s.SetTimeBase(64, 1, rate<<(code&7))
		}
	}
	return raw.New(in, s, options), options.Err()
}
