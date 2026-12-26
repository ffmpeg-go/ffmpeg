// The videos of Loki Software with Motion JPEG pictures
// Copyright (c) 2011-2012 Paul B Mahol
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

// Ported to Go from libavformat/smjpeg.c, smjpegdec.c and smjpegenc.c in FFmpeg 9.1.

package oldvideo

import (
	"errors"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the marks of the chunks.
const (
	lokiMark    = "\x00\x0ASMJPEG"
	lokiText    = "_TXT"
	lokiSound   = "_SND"
	lokiVideo   = "_VID"
	lokiEnd     = "HEND" // The end of the header.
	lokiSamples = "sndD"
	lokiPicture = "vidD"
	lokiDone    = "DONE" // The end of the file.
)

const lokiADPCM avcodec.ID = "adpcm_ima_smjpeg"

// lokiTags lists the codecs: first those of the video, and then those of the audio.
var lokiTags = avformat.TagTables{
	{{ID: avcodec.MJPEG, Tag: avformat.MakeTag("JFIF")}},
	{{ID: lokiADPCM, Tag: avformat.MakeTag("APCM")}, {ID: pcm16, Tag: avformat.MakeTag("NONE")}},
}

func init() {
	loki := avformat.Descriptor{Name: "smjpeg", LongName: "Loki SDL MJPEG", Extensions: []string{"mjpg"}}
	register(avformat.DemuxerDescriptor{Descriptor: loki, GenericIndex: true}, isMark(lokiMark), openLoki)
	loki.Extensions = nil
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: loki, AudioCodec: pcm16, VideoCodec: avcodec.MJPEG, OneStreamPerType: true, GlobalHeader: true, EqualTimes: true,
		Tags: lokiTags, New: func(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
			return &lokiMuxer{out: out}, nil
		},
	})
}

func openLoki(f *file) error {
	f.Skip(int64(len(lokiMark)))
	if version := f.Big32(); version != 0 {
		f.in.Warn(fmt.Sprintf("Unknown version %d", version))
	}
	duration := int64(f.Big32()) // In milliseconds.
	streams := map[string]*avformat.Stream{}
	f.read = func(p *avcodec.Packet) error { return readLoki(f, p, streams) }
	for !f.EOF() {
		mark := f.Tag()
		if mark == lokiEnd {
			return nil
		}
		if mark != lokiText && mark != lokiSound && mark != lokiVideo {
			return fmt.Errorf("the header has an unknown part %q: %w", mark, avutil.ErrInvalidData)
		}
		size := int64(f.Big32())
		if mark == lokiText {
			const most = 512
			text, err := f.Bytes(size)
			if err != nil || size == 0 || size > most {
				return fmt.Errorf("a comment is not correct: %w", avutil.ErrInvalidData)
			}
			f.in.Metadata.Set("comment", cString(text))
			continue
		}
		kind, least := lokiPicture, int64(12)
		if mark == lokiSound {
			kind, least = lokiSamples, 8
		}
		if streams[kind] != nil {
			return errors.New("more than one stream of the same type is not supported")
		}
		if size < least {
			return fmt.Errorf("the description of a stream has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		s := addLoki(f, mark)
		s.Duration = duration
		s.SetTimeBase(32, 1, 1000)
		streams[kind] = s
		f.Skip(size - least)
	}
	return io.EOF
}

// addLoki reads the description of a stream and adds the stream.
//
// Parameters:
//   - f: the file.
//   - mark: the type of the stream.
func addLoki(f *file, mark string) *avformat.Stream {
	if mark == lokiVideo {
		frames, width, height := f.Big32(), f.Big16(), f.Big16()
		s := f.addVideo(avcodec.None, int(width), int(height), 1, 1000)
		s.Frames, s.Tag = int64(frames), f.Uint32(little)
		s.ID = avformat.CodecFor(lokiTags[0], s.Tag)
		return s
	}
	rate, bits, channels := f.Big16(), f.Byte(), f.Byte()
	s := f.addAudio(avcodec.None, int(rate), 1, int(bits))
	s.Layout = avutil.ChannelLayout{Channels: int(channels)}
	s.Tag = f.Uint32(little)
	s.ID = avformat.CodecFor(lokiTags[1], s.Tag)
	return s
}

// readLoki reads a packet.
//
// Parameters:
//   - f: the file.
//   - p: receives the packet.
//   - streams: the streams for the marks of the chunks.
func readLoki(f *file, p *avcodec.Packet, streams map[string]*avformat.Stream) error {
	if f.EOF() {
		return io.EOF
	}
	position, mark := f.Tell(), f.Tag()
	if mark == lokiDone {
		return io.EOF
	}
	s := streams[mark]
	if s == nil {
		return fmt.Errorf("the chunk %q has no stream: %w", mark, avutil.ErrInvalidData)
	}
	time, size := f.Big32(), f.Big32()
	err := f.ReadPacket(p, int(int32(size)))
	p.Stream, p.PTS, p.Position = s.Index, int64(time), position
	return err
}

// lokiMuxer writes the files of Loki Software.
type lokiMuxer struct {
	out      *avformat.Output
	duration uint32
}

// WriteHeader implements [avformat.Muxer].
func (m *lokiMuxer) WriteHeader() error {
	w := m.out.Writer
	w.WriteString(lokiMark)
	w.Big32(0) // The version.
	w.Big32(0) // The duration.
	m.out.NormalizeCreationTime()
	for key, value := range m.out.Metadata.All() {
		text := key + " = " + value
		w.WriteString(lokiText)
		w.Big32(uint32(len(text)))
		w.WriteString(text)
	}
	for _, s := range m.out.Streams {
		table, kind := lokiTags[:1], "video"
		if s.Type == avcodec.Audio {
			table, kind = lokiTags[1:], "audio"
		} else if s.Type != avcodec.Video {
			continue
		}
		tag, found := table.Tag(s.ID)
		if !found {
			return fmt.Errorf("the format does not support the %s codec %s", kind, s.ID)
		}
		if s.Type == avcodec.Audio {
			w.WriteString(lokiSound)
			w.Big32(8)
			w.Big16(uint16(s.SampleRate))
			w.Byte(byte(s.BitsPerCodedSample))
			w.Byte(byte(s.Layout.Channels))
		} else {
			w.WriteString(lokiVideo)
			w.Big32(12)
			w.Big32(0) // The number of frames.
			w.Big16(uint16(s.Width))
			w.Big16(uint16(s.Height))
		}
		w.Uint32(tag)
		s.SetTimeBase(32, 1, 1000)
	}
	w.WriteString(lokiEnd)
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *lokiMuxer) WritePacket(p *avcodec.Packet) error {
	w := m.out.Writer
	switch m.out.Streams[p.Stream].Type {
	case avcodec.Audio:
		w.WriteString(lokiSamples)
	case avcodec.Video:
		w.WriteString(lokiPicture)
	default:
		return nil
	}
	w.Big32(uint32(p.PTS))
	w.Big32(uint32(len(p.Data)))
	w.Write(p.Data)
	m.duration = uint32(max(int64(m.duration), p.PTS+p.Duration))
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (m *lokiMuxer) WriteTrailer() error {
	const durationAt = 12
	w := m.out.Writer
	if w.Seekable() {
		end := w.Tell()
		w.SeekTo(durationAt)
		w.Big32(m.duration)
		w.SeekTo(end)
	}
	w.WriteString(lokiDone)
	return nil
}
