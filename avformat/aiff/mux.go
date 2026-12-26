// The muxer for AIFF files
// Copyright (c) 2011 Carl Eugen Hoyos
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

// Ported to Go from libavformat/aiffenc.c in FFmpeg 9.1.

package aiff

import (
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	d := description
	d.Extensions = []string{"aif", "aiff", "afc", "aifc"}
	d.Options = []string{"write_id3v2", "id3v2_version"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, AudioCodec: "pcm_s16be", VideoCodec: avcodec.PNG, Tags: avformat.TagTables{tags}, New: newMuxer,
	})
}

// muxer writes AIFF files.
type muxer struct {
	out        *avformat.Output
	audio      *avformat.Stream
	pictures   map[*avformat.Stream][]byte
	writeID3   bool
	id3Version int

	form, frames, sound int64 // The positions of numbers that are not known at the start.
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{
		out: out, pictures: map[*avformat.Stream][]byte{},
		writeID3: options.Bool("write_id3v2", false), id3Version: options.Int("id3v2_version", 4, 3, 4),
	}
	for _, s := range out.Streams {
		if m.audio == nil && s.Type == avcodec.Audio {
			m.audio = s
		} else if s.Type != avcodec.Video {
			return nil, errors.New("AIFF allows only one audio stream and a picture")
		}
	}
	if m.audio == nil {
		return nil, errors.New("no audio stream present")
	}
	return m, options.Err()
}

// startChunk writes the header of a chunk.
//
// Parameters:
//   - tag, size: the type and the size of the chunk.
func (m *muxer) startChunk(tag string, size int) {
	m.out.Writer.WriteString(tag)
	m.out.Writer.Big32(uint32(size))
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	w, s := m.out.Writer, m.audio
	tag, found := m.out.Format.Tags.Tag(s.ID)
	if s.Tag != 0 {
		tag = s.Tag
	} else if !found {
		return fmt.Errorf("the codec %s is not supported", s.ID)
	}
	compressed := tag != avformat.MakeTag("NONE")

	m.startChunk("FORM", 0)
	m.form = w.Tell() - 4
	if compressed {
		if s.BlockAlign == 0 {
			return errors.New("block align not set")
		}
		w.WriteString("AIFC")
		m.startChunk("FVER", 4)
		w.Big32(versionAIFFC)
	} else {
		w.WriteString("AIFF")
	}
	for _, tag := range []string{"NAME", "AUTH", "(c) ", "ANNO"} {
		if text, found := m.out.Metadata.Get(textChunks[tag]); found {
			text += "\x00"[:len(text)&1]
			m.startChunk(tag, len(text))
			w.WriteString(text)
		}
	}
	if s.BitsPerCodedSample == 0 {
		s.BitsPerCodedSample = s.ID.BitsPerSample()
	}
	if s.BitsPerCodedSample == 0 {
		return errors.New("could not compute bits per sample")
	}
	if s.BlockAlign == 0 {
		s.BlockAlign = s.BitsPerCodedSample * s.Layout.Channels >> 3
	}
	m.writeCommon(tag, compressed)

	if (s.ID == "qdm2" || s.ID == "qcelp") && len(s.Extradata) > 0 {
		m.startChunk("wave", len(s.Extradata))
		w.Write(s.Extradata)
	}
	if s.Layout.Mask != 0 && s.Layout.Channels > 2 {
		m.startChunk("CHAN", 12)
		w.Write(isom.AppendLayoutMask(nil, s.Layout.Mask))
	}
	m.startChunk("SSND", 0)
	m.sound = w.Tell() - 4
	w.Zeros(8) // The position of the first sample and the size of a block.
	s.TimeBase = avutil.Rational{Num: 1, Den: s.SampleRate}
	return nil
}

// writeCommon writes the chunk with the format of the samples.
//
// Parameters:
//   - tag: the code of the codec.
//   - compressed: true for the format AIFF-C.
func (m *muxer) writeCommon(tag uint32, compressed bool) {
	w, s := m.out.Writer, m.audio
	size := 18
	if compressed {
		size = 24
	}
	m.startChunk("COMM", size)
	w.Big16(uint16(s.Layout.Channels))
	m.frames = w.Tell()
	w.Big32(0)
	w.Big16(uint16(s.BitsPerCodedSample))

	// Change the 64-bit number to one with 80 bits.
	rate := math.Float64bits(float64(s.SampleRate))
	w.Big16(uint16(rate>>52 + 16383 - 1023))
	w.Big64(1<<63 | rate<<11)
	if compressed {
		w.Uint32(tag)
		w.Big16(0) // The name of the codec.
	}
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	s := m.out.Streams[p.Stream]
	if s == m.audio {
		m.out.Writer.Write(p.Data)
	} else if _, found := m.pictures[s]; found {
		m.out.Warn(fmt.Sprintf("Got more than one picture in stream %d, ignoring.", p.Stream))
	} else {
		m.pictures[s] = append([]byte(nil), p.Data...)
	}
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	w := m.out.Writer
	dataEnd := w.Tell()
	w.Zeros(int(dataEnd & 1))
	if !w.Seekable() {
		return nil
	}
	if m.writeID3 {
		if err := m.writeTag(); err != nil {
			return err
		}
	}
	end := w.Tell()
	for _, field := range []struct{ position, value int64 }{
		{m.form, end - m.form - 4},
		{m.frames, (dataEnd - m.sound - 12) / int64(m.audio.BlockAlign)},
		{m.sound, dataEnd - m.sound - 4},
	} {
		w.SeekTo(field.position)
		w.Big32(uint32(field.value))
	}
	w.SeekTo(end)
	return nil
}

// writeTag writes the ID3 tag with the metadata and the pictures.
func (m *muxer) writeTag() error {
	if m.out.Metadata.Len() == 0 && len(m.out.Chapters) == 0 && len(m.pictures) == 0 {
		return nil
	}
	tag := id3.NewWriter(m.id3Version, "ID3")
	if err := tag.AddMetadata(m.out); err != nil {
		return err
	}
	for _, s := range m.out.Streams {
		if data, found := m.pictures[s]; found {
			if err := tag.AddPicture(s, data); err != nil {
				return err
			}
		}
	}
	data := tag.Finish(m.out.HeaderPadding)
	m.startChunk("ID3 ", len(data))
	m.out.Writer.Write(data)
	m.out.Writer.Zeros(len(data) & 1)
	return nil
}
