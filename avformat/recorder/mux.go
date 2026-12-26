// Muxers for the audio files of devices and sound programs
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Daniel Verkamp <daniel@drv.nu>
// Copyright (c) 2010 Rafael Carre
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

// Ported to Go from libavformat/daudenc.c, rsoenc.c and soxenc.c in FFmpeg 9.1.

package recorder

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	audiofile.RegisterMuxer(avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "sox", LongName: "SoX (Sound eXchange) native", Extensions: []string{"sox"}},
		AudioCodec: "pcm_s32le", NoTimestamps: true,
	}, createSoX)
	audiofile.RegisterMuxer(avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "rso", LongName: "Lego Mindstorms RSO", Extensions: []string{"rso"}},
		AudioCodec: "pcm_u8", NoTimestamps: true, Tags: avformat.TagTables{{{ID: "pcm_u8", Tag: 0x0100}, {ID: "adpcm_ima_wav", Tag: 0x0101}}},
	}, createRSO)
	audiofile.RegisterMuxer(avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "daud", LongName: "D-Cinema audio", Extensions: []string{"302"}},
		AudioCodec: "pcm_s24daud", OnlyUsualCodecs: true, NoTimestamps: true,
	}, createDAUD)
}

// createSoX prepares the muxer for SoX files.
//
// Parameters:
//   - f: the file.
func createSoX(f *audiofile.NewFile) error {
	const fixed = 28 // The size of the header without its first 4 bytes and without the comment.
	var order interface {
		binary.ByteOrder
		binary.AppendByteOrder
	} = little
	mark := ".SoX"
	switch f.Stream.ID {
	case "pcm_s32le":
	case "pcm_s32be":
		order, mark = big, "XoS."
	default:
		return fmt.Errorf("the format does not support the codec %s, but only pcm_s32le and pcm_s32be", f.Stream.ID)
	}
	comment, _ := f.Out.Metadata.Get("comment")
	padded := (len(comment) + 7) &^ 7
	header := uint32(fixed + padded)
	f.Header = func() {
		data := order.AppendUint32([]byte(mark), header)
		data = order.AppendUint64(data, 0) // The number of samples.
		data = order.AppendUint64(data, math.Float64bits(float64(f.Stream.SampleRate)))
		data = order.AppendUint32(data, uint32(f.Stream.Layout.Channels))
		f.Write(order.AppendUint32(data, uint32(padded)))
		f.WriteString(comment)
		f.Zeros(padded - len(comment))
	}
	f.SeekableEnd = func(size int64) error {
		samples := (size - int64(header) - 4) >> 2
		f.Patch(8, func() { f.Write(order.AppendUint64(nil, uint64(samples))) })
		return nil
	}
	return nil
}

// createRSO prepares the muxer for RSO files.
//
// Parameters:
//   - f: the file.
func createRSO(f *audiofile.NewFile) error {
	const header = 8
	s := f.Stream
	if s.ID != "pcm_u8" {
		return fmt.Errorf("the muxer does not support the codec %s", s.ID)
	}
	if s.Layout.Channels != 1 {
		return errors.New("the format supports only one channel")
	}
	if s.SampleRate > math.MaxUint16 {
		return fmt.Errorf("the format does not support the sample rate %d", s.SampleRate)
	}
	f.Header = func() {
		f.Big16(uint16(s.Tag))
		f.Big16(0) // The size of the data.
		f.Big16(uint16(s.SampleRate))
		f.Big16(0) // The mode: the sound does not repeat.
	}
	f.End = func(size int64) error {
		if size -= header; size > math.MaxUint16 {
			f.Out.Warn(fmt.Sprintf("the data has %d bytes, but the format supports only 65535", size))
			size = math.MaxUint16
		}
		f.Patch(2, func() { f.Big16(uint16(size)) })
		return nil
	}
	return f.MustSeek()
}

// createDAUD prepares the muxer for the audio of digital cinemas.
//
// Parameters:
//   - f: the file.
func createDAUD(f *audiofile.NewFile) error {
	if s := f.Stream; s.Layout.Channels != 6 || s.SampleRate != 96000 {
		return fmt.Errorf("the format supports only 6 channels with 96000 Hz, but the stream has %d channels with %d Hz", s.Layout.Channels, s.SampleRate)
	}
	f.Packet = func(p *avcodec.Packet) error {
		f.Big16(uint16(len(p.Data)))
		f.Big16(0x8010)
		f.Write(p.Data)
		return nil
	}
	return f.Out.AddFilter(f.Stream, "pcm_rechunk", map[string]string{"n": "2000", "pad": "0"})
}
