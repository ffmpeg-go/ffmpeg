// Demuxer and muxer for IVF
// Copyright (c) 2010 David Conrad
// Copyright (c) 2010 Reimar Döffinger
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

// Ported to Go from libavformat/ivfdec.c and libavformat/ivfenc.c in FFmpeg 9.1.

// Package ivf reads and writes IVF files. An IVF file contains one video stream with the codec VP8, VP9 or AV1.
//
// All numbers are little-endian. The file has a header of 32 bytes. Before each packet are its size, in 4 bytes, and its
// time, in 8 bytes.
package ivf

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	signature       = "DKIF"
	headerSize      = 32
	packetHeader    = 12
	frameCountField = 24 // The position of the number of frames in the file.
)

// tags contains the codes of the codecs that the muxer supports.
var tags = avformat.ParseTags(`
vp8: VP80
vp9: VP90
av1: AV01`)

func init() {
	d := avformat.Descriptor{Name: "ivf", LongName: "On2 IVF"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, Probe: probe, GenericIndex: true, Open: open})
	d.Extensions = []string{"ivf"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, VideoCodec: avcodec.VP8, Tags: avformat.TagTables{tags}, OneStreamPerType: true, New: newMuxer,
	})
}

// probe examines the start of a file.
//
// Parameters:
//   - data: the start of the file.
func probe(data []byte) int {
	if len(data) >= 8 && string(data[:4]) == signature && binary.LittleEndian.Uint32(data[4:]) == headerSize<<16 {
		return avformat.ProbeScoreMax - 2
	}
	return 0
}

// demuxer reads a file.
type demuxer struct{ in *avformat.Input }

// open reads the header.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	r, order := in.Reader, binary.LittleEndian
	r.Skip(8) // The signature, the version and the size of the header.
	tag := r.Uint32(order)
	video := avcodec.Parameters{
		Type: avcodec.Video, Tag: tag, ID: avformat.CodecFor(riff.VideoTags, tag),
		Width: int(r.Uint16(order)), Height: int(r.Uint16(order)),
	}
	rate, scale, frames := r.Uint32(order), r.Uint32(order), int32(r.Uint32(order))
	r.Skip(4)
	base, _ := avutil.Reduce(int64(scale), int64(rate), 1<<31-1)
	if base.Num <= 0 || base.Den <= 0 {
		return nil, errors.New("the time base of the IVF file is not correct")
	}
	s := in.AddStream(video, base)
	// Usually a time unit is the duration of a frame.
	s.Frames, s.Duration, s.Parsing = int64(frames), int64(frames), avformat.ParseHeaders
	return &demuxer{in}, options.Err()
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r, order := d.in.Reader, binary.LittleEndian
	size, pts := int32(r.Uint32(order)), int64(r.Uint64(order))
	switch {
	case r.Err() != nil:
		return r.Err()
	case r.EOF():
		return io.EOF
	case size < 0:
		return fmt.Errorf("the size of an IVF packet is not correct: %w", avutil.ErrInvalidData)
	}
	if err := r.ReadPacket(p, int(size)); err != nil {
		return err
	}
	p.PTS = pts
	p.Position -= packetHeader
	return nil
}

// muxer writes a file.
type muxer struct {
	avformat.RawMuxer
	frames uint32
}

// newMuxer makes a muxer.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	var err error
	switch s := out.Streams[0]; s.ID {
	case avcodec.VP8:
	case avcodec.VP9:
		err = out.AddFilter(s, "vp9_superframe", nil)
	case avcodec.AV1:
		err = out.AddFilter(s, "av1_metadata", map[string]string{"td": "insert"})
	default:
		err = errors.New("the IVF muxer supports only VP8, VP9 and AV1")
	}
	return &muxer{RawMuxer: avformat.RawMuxer{Out: out}}, errors.Join(err, options.Err())
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	w, s := m.Out.Writer, m.Out.Streams[0]
	tag, _ := avformat.TagTables{tags}.Tag(s.ID)
	w.WriteString(signature)
	w.Uint16(0) // The version.
	w.Uint16(headerSize)
	w.Uint32(tag)
	w.Uint16(uint16(s.Width))
	w.Uint16(uint16(s.Height))
	w.Uint32(uint32(s.TimeBase.Den))
	w.Uint32(uint32(s.TimeBase.Num))
	w.Uint32(1<<32 - 1) // The number of frames is not known yet.
	w.Uint32(0)
	return w.Err()
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	w := m.Out.Writer
	w.Uint32(uint32(len(p.Data)))
	w.Uint64(uint64(p.PTS))
	m.frames++
	return m.RawMuxer.WritePacket(p)
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	w := m.Out.Writer
	if end := w.Tell(); w.Seekable() && w.CanSeekTo(frameCountField) {
		w.SeekTo(frameCountField)
		w.Uint32(m.frames)
		w.SeekTo(end)
	}
	return w.Err()
}
