// Demuxer and muxer for ASTC pictures
// Copyright (c) 2026 Jun Zhao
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

// Ported to Go from libavformat/astcdec.c and libavformat/astcenc.c in FFmpeg 9.1.

// Package astc reads and writes files with one compressed picture for graphics cards. The compression is ASTC (Adaptive Scalable
// Texture Compression), and the files are those of the program astcenc, and KTX files.
package astc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var little = binary.LittleEndian

const (
	codec avcodec.ID = "astc"

	mark       = "\x13\xAB\xA1\x5C"
	headerSize = 16 // The size of the header. The decoder gets it as the extradata.
	blockBytes = 16 // Each block has this size in the file. The number of its points is different.
	mostSize   = 1<<24 - 1
)

// register adds the demuxer and the muxer for a format with one picture.
//
// Parameters:
//   - d: the description of the format, without its functions and options.
//   - probe: examines the start of a file.
//   - open: reads the header, adds the stream, and returns the size of the picture data.
//   - options: the options of the muxer.
//   - newMuxer: makes the muxer.
func register(d avformat.Descriptor, probe func(start []byte) int, open func(in *avformat.Input) (int64, error), options []string,
	newMuxer func(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error)) {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: d, Probe: probe, NoTimestamps: true,
		Open: func(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
			size, err := open(in)
			if err != nil {
				return nil, err
			}
			return &demuxer{in: in, size: int(size)}, nil
		},
	})
	d.Options = options
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, VideoCodec: codec, OnlyUsualCodecs: true, OneStreamPerType: true, NoTimestamps: true, New: newMuxer,
	})
}

func init() {
	register(avformat.Descriptor{
		Name: "astc", LongName: "ASTC (Adaptive Scalable Texture Compression)", Extensions: []string{"astc"},
	}, func(start []byte) int {
		if len(start) >= headerSize && bytes.HasPrefix(start, []byte(mark)) {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openBlocks, nil, func(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
		return &muxer{picture: picture{out: out}}, options.Err()
	})
}

// demuxer reads the data of the picture. It is one packet.
type demuxer struct {
	in    *avformat.Input
	size  int
	fault error // The error of a file that is too short. The demuxer repeats it, so that it does not look like a normal end.
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	if d.fault != nil {
		return d.fault
	}
	if d.size == 0 {
		return io.EOF
	}
	if err := d.in.Reader.ReadPacket(p, d.size); err != nil && err != io.EOF {
		return err
	}
	if n := len(p.Data); n < d.size {
		p.Release()
		d.fault = fmt.Errorf("truncated image: got %d of %d bytes: %w", n, d.size, avutil.ErrInvalidData)
		return d.fault
	}
	p.Key, d.size = true, 0
	return nil
}

// block is the number of points in one block of a picture.
type block struct{ width, height, depth int }

// dataSize returns the number of bytes for a picture.
//
// Parameters:
//   - width, height: the size of the picture.
func (b block) dataSize(width, height int) int64 {
	return int64((width+b.width-1)/b.width) * int64((height+b.height-1)/b.height) * blockBytes
}

// uint24 reads a number with 24 bits.
//
// Parameters:
//   - b: the bytes.
func uint24(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }

// addStream adds the stream with the picture.
//
// Parameters:
//   - in: the input.
//   - width, height: the size of the picture.
//   - format: the format after the decompression.
//   - header: the extradata.
func addStream(in *avformat.Input, width, height int, format avutil.PixelFormat, header []byte) *avformat.Stream {
	return in.AddStream(avcodec.Parameters{
		Type: avcodec.Video, ID: codec, Width: width, Height: height, PixelFormat: format, Extradata: header,
	}, avutil.Rational{Num: 1, Den: 1})
}

// openBlocks reads the header of a file of astcenc.
//
// Parameters:
//   - in: the input.
func openBlocks(in *avformat.Input) (size int64, err error) {
	h, err := in.Reader.Bytes(headerSize)
	if err != nil || string(h[:len(mark)]) != mark {
		return 0, fmt.Errorf("this is not an ASTC file: %w", avutil.ErrInvalidData)
	}
	b := block{int(h[4]), int(h[5]), int(h[6])}
	width, height, depth := uint24(h[7:]), uint24(h[10:]), uint24(h[13:])
	if b.width == 0 || b.height == 0 || b.depth == 0 || width == 0 || height == 0 || depth != 1 {
		return 0, fmt.Errorf("invalid ASTC header: block %dx%dx%d, image %dx%dx%d: %w",
			b.width, b.height, b.depth, width, height, depth, avutil.ErrInvalidData)
	}
	if size = b.dataSize(width, height); size > math.MaxInt32 {
		return 0, fmt.Errorf("the image is too large (%d bytes): %w", size, avutil.ErrInvalidData)
	}
	addStream(in, width, height, avutil.PixelFormatRGBA, h).Duration = 1
	return size, nil
}

// errExtradata is the error for a stream whose extradata is not the header of an ASTC file.
var errExtradata = errors.New("the muxer needs the block size and the dimensions from the encoder in the extradata")

// picture is the common part of the muxers. It makes sure that the file has only one picture.
type picture struct {
	out     *avformat.Output
	written bool
}

// writeData writes the data of a packet.
//
// Parameters:
//   - p: the packet.
func (w *picture) writeData(p *avcodec.Packet) error {
	if w.written {
		return errors.New("the file can have only one image")
	}
	w.written = true
	w.out.Writer.Write(p.Data)
	return w.out.Writer.Err()
}

// WriteTrailer implements [avformat.Muxer].
func (w *picture) WriteTrailer() error { return nil }

// muxer writes the files of astcenc.
type muxer struct{ picture }

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	header := m.out.Streams[0].Extradata
	if len(header) < headerSize {
		return errExtradata
	}
	m.out.Writer.Write(header[:headerSize])
	return m.out.Writer.Err()
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error { return m.writeData(p) }
