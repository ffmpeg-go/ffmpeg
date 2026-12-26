// The demuxer for TAK files
// Copyright (c) 2012 Paul B Mahol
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

//
// Ported to Go from libavformat/takdec.c in FFmpeg 9.1.

// Package tak reads TAK files, which contain lossless audio. A file has blocks with metadata and then the frames.
package tak

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/tak"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/apetag"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const signature = "tBaK"

// These are the types of the blocks. The demuxer ignores all other types.
const (
	blockEnd        = 0
	blockStreamInfo = 1
	blockEncoder    = 4
	blockMD5        = 6
	blockLastFrame  = 7
)

const (
	checksumSize  = 3
	md5Size       = 16
	lastFrameSize = 8
	noEnd         = -1 // The file does not tell the position of the last frame.
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "tak", LongName: "raw TAK", Extensions: []string{"tak"}, Options: raw.Options},
		Probe:      probe, GenericIndex: true, Open: open,
	})
}

func probe(start []byte) int {
	if len(start) >= len(signature) && string(start[:len(signature)]) == signature {
		return avformat.ProbeScoreExtension
	}
	return 0
}

// demuxer reads the frames as blocks of bytes. The parser divides them.
type demuxer struct {
	*raw.Demuxer
	in     *avformat.Input
	stream *avformat.Stream
	end    int64 // The position after the last frame, or noEnd. Before the end of the metadata it is relative to that point.
}

func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	s := in.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: "tak"}, avutil.Rational{Num: 1, Den: 90000})
	d := &demuxer{Demuxer: raw.New(in, s, options), in: in, stream: s, end: noEnd}
	r := in.Reader
	if string(r.Peek(len(signature))) != signature {
		return d, nil // The file has only frames.
	}
	r.Skip(int64(len(signature)))
	for !r.EOF() {
		kind := r.Byte() & 0x7F
		var size [4]byte
		r.Read(size[:3])
		more, err := d.readBlock(kind, int64(binary.LittleEndian.Uint32(size[:])))
		if err != nil {
			return nil, err
		}
		if !more {
			return d, nil
		}
	}
	return nil, io.EOF
}

// readBlock reads a block with metadata. The result is false after the last block.
//
// Parameters:
//   - kind: the type of the block.
//   - size: the number of bytes, which includes the checksum.
func (d *demuxer) readBlock(kind byte, size int64) (more bool, err error) {
	r := d.in.Reader
	switch kind {
	case blockEnd:
		if r.Seekable() {
			apetag.Read(d.in)
		}
		if d.end != noEnd {
			d.end += r.Tell()
		}
		return false, nil
	case blockStreamInfo, blockEncoder, blockLastFrame, blockMD5:
	default:
		r.Skip(size)
		return true, r.Err()
	}

	isFixed := kind == blockMD5 && size != md5Size+checksumSize || kind == blockLastFrame && size != lastFrameSize+checksumSize
	if isFixed || size <= checksumSize || kind == blockStreamInfo && len(d.stream.Extradata) > 0 {
		return false, fmt.Errorf("the size %d of a block with the type %d: %w", size, kind, avutil.ErrInvalidData)
	}
	data, err := r.Bytes(size)
	if err != nil {
		return false, err
	}
	if !tak.IsIntact(data) {
		d.in.Warn(fmt.Sprintf("%d metadata block CRC error.", kind))
		if d.in.Detection&avformat.DetectExplode != 0 {
			return false, avutil.ErrInvalidData
		}
	}
	switch data = data[:size-checksumSize]; kind {
	case blockStreamInfo:
		return true, d.setInfo(data)
	case blockLastFrame:
		// The position has 40 bits, and the size of the frame has 24 bits.
		const positionBits = 40
		value := binary.LittleEndian.Uint64(data)
		d.end = int64(value&(1<<positionBits-1) + value>>positionBits)
	}
	return true, nil
}

// setInfo sets the properties of the stream.
//
// Parameters:
//   - data: the description of the stream.
func (d *demuxer) setInfo(data []byte) error {
	info, err := tak.ParseInfo(data)
	if err != nil {
		return err
	}
	s := d.stream
	s.BitsPerCodedSample, s.SampleRate, s.Extradata = info.Depth, info.SampleRate, data
	if s.Layout = (avutil.ChannelLayout{Channels: info.Channels}); info.Layout != 0 {
		s.Layout = avutil.LayoutFromMask(info.Layout)
	}
	s.SetTimeBase(64, 1, int64(info.SampleRate))
	if s.Start = 0; info.Samples > 0 {
		s.Duration = info.Samples
	}
	return nil
}

// ReadPacket reads the next block of bytes.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	if d.end == noEnd {
		return d.Demuxer.ReadPacket(p)
	}
	const most = 1024
	r := d.in.Reader
	size := min(d.end-r.Tell(), most)
	if size <= 0 {
		return io.EOF
	}
	return r.ReadPacket(p, int(size))
}
