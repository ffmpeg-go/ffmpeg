// The demuxer and the muxer for AU files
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

// Ported to Go from libavformat/au.c in FFmpeg 9.1.

// Package au reads and writes the AU files of Sun, which contain a short header and one audio stream.
package au

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	signature   = ".snd"
	headerSize  = 24
	unknownSize = math.MaxUint32 // The size if the program that made the file could not go back to write it.
	tagG726     = 0x37323632     // The code of G.726 with 2 bits. Only FFmpeg uses it.
)

// tags lists the codes of the codecs.
var tags = avformat.ParseTags(`
pcm_mulaw: 0x1
pcm_s8: 0x2
pcm_s16be: 0x3
pcm_s24be: 0x4
pcm_s32be: 0x5
pcm_f32be: 0x6
pcm_f64be: 0x7
adpcm_g726le: 0x17 0x19 0x1A 0x37323632
adpcm_g722: 0x18
pcm_alaw: 0x1B
`)

// bitsG726 gives the number of bits in a sample for each code of G.726.
var bitsG726 = map[uint32]int{23: 4, 25: 3, 26: 5, tagG726: 2}

func init() {
	d := avformat.Descriptor{Name: "au", LongName: "Sun AU"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, Probe: probe, Open: open})
	d.Extensions = []string{"au"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, AudioCodec: "pcm_s16be", Tags: avformat.TagTables{tags}, OneStreamPerType: true, NoTimestamps: true, New: newMuxer,
	})
}

// probe implements the function Probe of the descriptor. No field of the header can be zero.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if len(start) < headerSize || string(start[:4]) != signature {
		return 0
	}
	for i := 4; i < headerSize; i += 4 {
		if string(start[i:i+4]) == "\x00\x00\x00\x00" {
			return 0
		}
	}
	return avformat.ProbeScoreMax
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	if r.Tag() != signature {
		return nil, avutil.ErrInvalidData
	}
	size, dataSize := int32(r.Big32()), r.Big32()
	if dataSize > math.MaxInt32 && dataSize != unknownSize {
		return nil, fmt.Errorf("invalid negative data size '%d' found: %w", int32(dataSize), avutil.ErrInvalidData)
	}
	tag, rate, channels := r.Big32(), r.Big32(), r.Big32()
	if size > headerSize {
		text, err := r.Bytes(int64(size) - headerSize)
		if err != nil {
			return nil, io.EOF
		}
		readAnnotation(&in.Metadata, string(text))
	}

	id := (avformat.TagTables{tags}).Codec(tag)
	if id == avcodec.None {
		return nil, fmt.Errorf("unknown or unsupported codec tag: %d: %w", tag, avutil.ErrUnsupported)
	}
	bits, block := id.BitsPerSample(), 0
	if id == "adpcm_g726le" {
		bits = bitsG726[tag]
		if tag != tagG726 {
			block = bits
		}
	}
	if channels == 0 || int64(channels) >= int64(math.MaxInt32/(1024*bits>>3)) {
		return nil, fmt.Errorf("invalid number of channels %d: %w", channels, avutil.ErrInvalidData)
	}
	if rate == 0 || rate > math.MaxInt32 {
		return nil, fmt.Errorf("invalid sample rate: %d: %w", rate, avutil.ErrInvalidData)
	}
	if block == 0 {
		block = max(bits*int(channels)/8, 1)
	}
	s := in.AddStream(avcodec.Parameters{
		Type: avcodec.Audio, Tag: tag, ID: id, Layout: avutil.ChannelLayout{Channels: int(channels)}, SampleRate: int(rate),
		BitsPerCodedSample: bits, BitRate: int64(channels * rate * uint32(bits)), BlockAlign: block,
	}, avutil.Rational{Num: 1, Den: int(rate)})
	s.Start = 0
	if dataSize != unknownSize {
		s.Duration = int64(dataSize) * 8 / (int64(channels) * int64(bits))
	}
	return avformat.NewPCMDemuxer(in, s), nil
}

// keys lists the metadata that a file can contain.
var keys = []string{"Title", "Artist", "Album", "Track", "Genre"}

// readAnnotation reads the metadata.
//
// Parameters:
//   - metadata: the destination.
//   - text: one line for each value. The text ends at the first zero byte after a value.
func readAnnotation(metadata *avutil.Dict, text string) {
	for {
		// The name of a value can contain the end of a line, but not a zero byte.
		end := strings.IndexAny(text, "=\x00")
		if end < 0 || text[end] == 0 {
			return
		}
		name := text[:end]
		text = text[end+1:]
		if end = strings.IndexAny(text, "\n\x00"); end < 0 {
			return
		}
		for _, key := range keys {
			if strings.EqualFold(name, key) {
				metadata.Set(strings.ToLower(key), text[:end])
			}
		}
		if text[end] == 0 {
			return
		}
		text = text[end+1:]
	}
}

// muxer writes AU files.
type muxer struct {
	avformat.RawMuxer
	headerSize int64
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	return &muxer{RawMuxer: avformat.RawMuxer{Out: out}}, nil
}

// codecTag returns the code of the codec.
//
// Parameters:
//   - p: the parameters of the stream.
func (m *muxer) codecTag(p *avcodec.Parameters) (uint32, error) {
	if p.ID != "adpcm_g726le" {
		tag, found := m.Out.Format.Tags.Tag(p.ID)
		if !found {
			return 0, errors.New("unsupported codec")
		}
		return tag, nil
	}
	bits := p.BitsPerCodedSample
	if bits <= 0 {
		if p.BitRate <= 0 || p.SampleRate <= 0 || p.Layout.Channels <= 0 {
			return 0, errors.New("cannot determine G.726LE bit width")
		}
		bits = int(avutil.Rescale(p.BitRate, 1, int64(p.SampleRate)*int64(p.Layout.Channels), avutil.RoundNearest))
	}
	for tag, b := range bitsG726 {
		if b != bits {
			continue
		}
		if tag == tagG726 {
			m.Out.Warn("Sun AU has no standard encoding for 2-bit G.726LE; writing non-standard '7262' tag")
		}
		return tag, nil
	}
	return 0, fmt.Errorf("unsupported G.726LE bit width %d", bits)
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	w, s := m.Out.Writer, m.Out.Streams[0]
	tag, err := m.codecTag(&s.Parameters)
	if err != nil {
		return err
	}
	var lines []string
	for _, key := range keys {
		if value, found := m.Out.Metadata.Get(key); found {
			lines = append(lines, key+"="+value)
		}
	}
	// The text ends with a zero byte, and its size is a multiple of 8.
	text := strings.Join(lines, "\n") + strings.Repeat("\x00", 8)
	text = text[:len(text)&^7]
	m.headerSize = int64(headerSize + len(text))

	w.WriteString(signature)
	for _, v := range []uint32{uint32(m.headerSize), unknownSize, tag, uint32(s.SampleRate), uint32(s.Layout.Channels)} {
		w.Big32(v)
	}
	w.WriteString(text)
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	w := m.Out.Writer
	if end := w.Tell(); w.Seekable() && end < math.MaxInt32 {
		w.SeekTo(8)
		w.Big32(uint32(end - m.headerSize))
		w.SeekTo(end)
	}
	return nil
}
