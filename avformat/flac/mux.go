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

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/flac"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/cover"
	"github.com/avsuite-go/ffmpeg/avformat/flacpicture"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avformat/vorbiscomment"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "flac", LongName: "raw FLAC", Extensions: []string{"flac"},
			Options: []string{"write_header"},
		},
		AudioCodec: flac.ID, VideoCodec: avcodec.PNG, NoTimestamps: true, New: newMuxer,
	})
}

// maxBlock is the largest size of a metadata block.
const maxBlock = 1<<24 - 1

// usualPadding is the number of empty bytes that let other programs change the metadata later.
const usualPadding = 8192

// muxer writes a FLAC file.
type muxer struct {
	cover.Queue
	header   bool
	info     []byte                               // The last STREAMINFO block from the encoder.
	pictures map[*avformat.Stream]*avcodec.Packet // The pictures come into the file in the order of the streams.
}

// newMuxer makes a muxer.
//
// Parameters:
//   - out: the output. It must have one stream of FLAC. The other streams are pictures.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{Queue: cover.Queue{Out: out}, header: options.Bool("write_header", true), pictures: map[*avformat.Stream]*avcodec.Packet{}}
	m.Init(m)
	for i, s := range out.Streams {
		switch {
		case s.Type == avcodec.Audio && m.Audio == nil && s.ID == flac.ID:
			m.Audio = s
		case s.Type == avcodec.Audio:
			return nil, errors.New("invalid audio stream. Exactly one FLAC audio stream is required")
		case s.Type != avcodec.Video:
			return nil, errors.New("only audio streams and pictures are allowed in FLAC")
		case !s.Attached():
			out.Warn(fmt.Sprintf("Video stream #%d is not an attached picture. Ignoring", i))
		case s.ID == avcodec.GIF:
			return nil, fmt.Errorf("GIF image support: %w", avutil.ErrUnsupported)
		case !m.header:
			return nil, errors.New("can't write attached pictures without a header")
		default:
			m.Missing++
		}
	}
	if m.Audio == nil {
		return nil, errors.New("no audio stream present")
	}
	layout := m.Audio.Layout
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
	m.Out.Writer.Write([]byte{first, byte(len(data) >> 16), byte(len(data) >> 8), byte(len(data))})
	m.Out.Writer.Write(data)
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	if !m.header {
		return nil
	}
	info := flac.FindStreamInfo(m.Audio.Extradata)
	if info == nil {
		return fmt.Errorf("the stream has no STREAMINFO block: %w", avutil.ErrInvalidData)
	}
	m.Out.Writer.WriteString(flac.Marker)
	m.writeBlock(flac.BlockStreamInfo, info, false)
	if m.Missing > 0 {
		return nil
	}
	return m.StartAudio()
}

// WritePicture implements [cover.Handler].
func (m *muxer) WritePicture(s *avformat.Stream, p *avcodec.Packet) error {
	m.pictures[s] = p.Share()
	return nil
}

// StartAudio implements [cover.Handler]. It writes the pictures and the metadata.
func (m *muxer) StartAudio() error {
	if !m.header {
		return nil
	}
	used := map[int]bool{}
	for _, s := range m.Out.Streams {
		p := m.pictures[s]
		if p == nil {
			continue
		}
		block, err := flacpicture.Append(nil, s, p.Data)
		p.Release()
		kind := id3.PictureType(s)
		if err == nil && used[kind] && (kind == id3.FileIcon || kind == id3.OtherFileIcon) {
			err = fmt.Errorf("duplicate attachment for type '%s'", id3.PictureTypes[kind])
		}
		if err == nil {
			used[kind] = true
			m.writeBlock(flac.BlockPicture, block, false)
		} else if m.Out.Detection&avformat.DetectExplode != 0 {
			return err
		} else {
			m.Out.Warn(err.Error())
		}
	}
	m.pictures = nil
	padding := m.Out.HeaderPadding
	if padding < 0 {
		padding = usualPadding
	}
	padding = min(padding, maxBlock)
	comments := vorbiscomment.Append(nil, &m.Out.Metadata, m.Out.Vendor())
	if len(comments) >= maxBlock-3 {
		return errors.New("the metadata is too large")
	}
	m.writeBlock(flac.BlockVorbisComment, comments, padding == 0)
	if padding > 0 {
		m.writeBlock(flac.BlockPadding, make([]byte, padding), true)
	}
	return nil
}

// WriteAudio implements [cover.Handler].
func (m *muxer) WriteAudio(p *avcodec.Packet) error {
	if info := p.SideData.Get(avcodec.SideNewExtradata); len(info) == flac.StreamInfoSize {
		m.info = info
	}
	m.Out.Writer.Write(p.Data)
	return nil
}

// WriteTrailer implements [avformat.Muxer]. It writes the last STREAMINFO block at the start of the file.
func (m *muxer) WriteTrailer() error {
	if err := m.Finish(); err != nil {
		return err
	}
	if !m.header || m.info == nil {
		return nil
	}
	w := m.Out.Writer
	if !w.Seekable() {
		m.Out.Warn("unable to rewrite FLAC header.")
		return nil
	}
	end := w.Tell()
	w.SeekTo(8)
	w.Write(m.info)
	w.SeekTo(end)
	return nil
}
