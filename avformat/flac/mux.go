// raw FLAC muxer
// Copyright (c) 2006-2009 Justin Ruggles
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

// Ported to Go from libavformat/flacenc.c and libavformat/flacenc_header.c in FFmpeg 9.1.

package flac

import (
	"errors"
	"fmt"
	"math"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avcodec/flac"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avformat/vorbiscomment"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "flac", LongName: "raw FLAC", Extensions: []string{"flac"},
			Options: []string{"write_header", "metadata_header_padding"},
		},
		AudioCodec: flac.ID, OnlyUsualCodecs: true, OneStreamPerType: true, NoTimestamps: true, New: newMuxer,
	})
}

// maxBlock is the largest size of a metadata block.
const maxBlock = 1<<24 - 1

// muxer writes a FLAC file.
type muxer struct {
	out     *avformat.Output
	header  bool
	padding int
	info    []byte // The last STREAMINFO block from the encoder.
}

// newMuxer makes a muxer.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{out: out, header: options.Bool("write_header", true)}
	m.padding = options.Int("metadata_header_padding", -1, -1, math.MaxInt32)
	if m.padding < 0 {
		m.padding = 8192
	}
	m.padding = min(m.padding, maxBlock)
	layout := out.Streams[0].Layout
	if layout.Mask == 0 || layout.Mask&^maxMask != 0 || flac.UsualLayout(layout) {
		return m, nil
	}
	if _, found := out.Metadata.Get(maskTag); found {
		out.Warn("A " + maskTag + " is already present, this muxer will not overwrite it.")
	} else {
		out.Metadata.Set(maskTag, fmt.Sprintf("%#x", layout.Mask))
	}
	return m, nil
}

// writeBlock writes a metadata block.
//
// Parameters:
//   - kind: the type of the block.
//   - data: the contents.
//   - last: true if this is the last block.
func (m *muxer) writeBlock(kind flac.BlockType, data []byte, last bool) {
	first := byte(kind)
	if last {
		first |= 0x80
	}
	m.out.Writer.Write([]byte{first, byte(len(data) >> 16), byte(len(data) >> 8), byte(len(data))})
	m.out.Writer.Write(data)
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	if !m.header {
		return nil
	}
	info := flac.FindStreamInfo(m.out.Streams[0].Extradata)
	if info == nil {
		return fmt.Errorf("the stream has no STREAMINFO block: %w", avutil.ErrInvalidData)
	}
	m.out.Writer.WriteString(flac.Marker)
	m.writeBlock(flac.BlockStreamInfo, info, false)
	comments := vorbiscomment.Append(nil, &m.out.Metadata, m.out.Vendor())
	if len(comments) >= maxBlock-3 {
		return errors.New("the metadata is too large")
	}
	m.writeBlock(flac.BlockVorbisComment, comments, m.padding == 0)
	if m.padding > 0 {
		m.writeBlock(flac.BlockPadding, make([]byte, m.padding), true)
	}
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	if info := p.SideData.Get(avcodec.SideNewExtradata); len(info) == flac.StreamInfoSize {
		m.info = info
	}
	m.out.Writer.Write(p.Data)
	return nil
}

// WriteTrailer implements [avformat.Muxer]. It writes the last STREAMINFO block at the start of the file.
func (m *muxer) WriteTrailer() error {
	if !m.header || m.info == nil {
		return nil
	}
	w := m.out.Writer
	if !w.Seekable() {
		m.out.Warn("unable to rewrite FLAC header.")
		return nil
	}
	end := w.Tell()
	w.SeekTo(8)
	w.Write(m.info)
	w.SeekTo(end)
	return nil
}
