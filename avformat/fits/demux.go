// Demuxer for FITS pictures
// Copyright (c) 2017 Paras Chadha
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

// Ported to Go from libavformat/fitsdec.c in FFmpeg 9.1.

// Package fits reads and writes FITS files (Flexible Image Transport System), the format of pictures from telescopes.
package fits

import (
	"bytes"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/fits"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	const codec = "fits"
	d := avformat.Descriptor{Name: "fits", LongName: "Flexible Image Transport System", Options: []string{"framerate"}}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: d, NoTimestamps: true,
		Probe: func(start []byte) int {
			if bytes.HasPrefix(start, []byte("SIMPLE  =                    T")) {
				return avformat.ProbeScoreMax - 1
			}
			return 0
		},
		Open: func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
			rate := avutil.Option(options, "framerate", avutil.Rational{Num: 1, Den: 1}, avutil.ParseFrameRate)
			s := in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: codec}, rate)
			s.SetTimeBase(64, int64(rate.Den), int64(rate.Num))
			return &demuxer{in: in, first: true}, nil
		},
	})
	d.Extensions, d.Options = []string{"fits"}, nil
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, VideoCodec: codec, OnlyUsualCodecs: true, OneStreamPerType: true, NoTimestamps: true, New: newMuxer,
	})
}

// demuxer reads FITS files. Each packet has the header and the data of one picture.
type demuxer struct {
	in    *avformat.Input
	first bool // The next header is the first one in the file.
}

// ReadPacket implements [avformat.Demuxer]. It ignores the parts of the file that are not pictures.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	for {
		h, err := d.readHeader(p)
		if err != nil {
			return err
		}
		size, isImage, err := h.DataSize()
		if err != nil {
			return err
		}
		if !isImage {
			if err := r.Skip(size); err != nil {
				return err
			}
			p.Release()
			p.PTS, p.DTS = avutil.NoTimestamp, avutil.NoTimestamp
			continue
		}
		if size > math.MaxInt32-int64(len(p.Data)) {
			return fmt.Errorf("the picture has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		p.Key, p.Duration = true, 1
		p.Data = p.Data[fits.LineSize:] // The decoder does not need the first line.
		return r.AppendPacket(p, int(size))
	}
}

// readHeader reads all blocks of a header.
//
// Parameters:
//   - p: the packet for the blocks.
func (d *demuxer) readHeader(p *avcodec.Packet) (*fits.Header, error) {
	h := fits.NewHeader(d.first)
	for read := d.in.Reader.ReadPacket; ; read = d.in.Reader.AppendPacket {
		start := len(p.Data)
		if err := read(p, fits.BlockSize); err != nil {
			return nil, err
		}
		if len(p.Data)-start < fits.BlockSize {
			return nil, fmt.Errorf("the header is not complete: %w", avutil.ErrInvalidData)
		}
		for ; start < len(p.Data); start += fits.LineSize {
			last, err := h.ParseLine(p.Data[start:], nil, d.in.Warn)
			if err != nil {
				return nil, err
			}
			if last {
				d.first = false
				return h, nil
			}
		}
	}
}
