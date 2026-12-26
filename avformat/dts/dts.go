// Copyright (C) 2015 foo86, 2004 Fabrice Bellard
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

// Ported to Go from libavformat/dtsdec.c, libavformat/dtshddec.c and libavformat/rawenc.c in FFmpeg 9.1.

// Package dts contains the demuxers and the muxer for files that contain only frames of DTS, and the demuxer for DTS-HD files.
package dts

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/dca"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	d := avformat.Descriptor{Name: "dts", LongName: "raw DTS", Extensions: []string{"dts"}}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, AudioCodec: avcodec.DTS, OnlyUsualCodecs: true, OneStreamPerType: true, NoTimestamps: true,
		New: avformat.NewRawMuxer,
	})
	d.Options = raw.Options
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: d, GenericIndex: true, Probe: probe,
		Open: func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
			stream := in.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.DTS}, avutil.Rational{Num: 1, Den: 90000})
			stream.Start = 0
			return raw.New(in, stream, options), nil
		},
	})
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "dtshd", LongName: "raw DTS-HD", Extensions: []string{"dtshd"}},
		GenericIndex: true, Probe: probeHD, Open: openHD,
	})
}

const substreamWord = 0x64582025 // The word at the start of an extension substream.

// probe examines the start of a file. It does not use the first bytes, because they can be the header of a different format.
//
// Parameters:
//   - data: the first bytes.
func probe(data []byte) int {
	const (
		ignored     = 4096
		frames      = 3         // There must be more frames than this number.
		mostSpace   = 32 * 1024 // The largest mean distance between two frames.
		leastChange = 600       // A lower mean change between samples shows that the data is PCM audio.
	)
	var counts dca.HeaderCounts
	var substreams substreamCounter
	change, changes := 0, 1
	start := min(ignored, len(data))
	for i := start; i < len(data)-2; i += 2 {
		if i >= 4 {
			a, b := int16(binary.LittleEndian.Uint16(data[i:])), int16(binary.LittleEndian.Uint16(data[i-4:]))
			if a != 0 || b != 0 {
				change += max(int(a)-int(b), int(b)-int(a))
				changes++
			}
		}
		if i == start {
			continue // The first word is not complete.
		}
		if binary.BigEndian.Uint32(data[i-2:]) == substreamWord {
			substreams.add(data, i-2)
		} else {
			counts.Add(data[i-2:])
		}
	}
	if substreams.count > frames {
		return avformat.ProbeScoreExtension + 1
	}
	most, total := counts.Most()
	if most > frames && len(data)/most < mostSpace && most*4 > total*3 && change/changes > leastChange {
		return avformat.ProbeScoreExtension + 1
	}
	return 0
}

// substreamCounter counts the extension substreams that come immediately one after the other.
type substreamCounter struct {
	count int
	next  int // The position of the next substream.
}

// add examines an extension substream.
//
// Parameters:
//   - data: the first bytes of the file.
//   - start: the position of the substream.
func (c *substreamCounter) add(data []byte, start int) {
	const shortestHeader = 16
	if start < c.next || len(data)-start < shortestHeader {
		return
	}
	r := bitio.NewReader(data[start:])
	r.Skip(42)
	extra := 4 * int(r.Bits(1))
	headerSize, size := int(r.Bits(8+extra))+1, int(r.Bits(16+extra))+1
	if headerSize%4 != 0 || size%4 != 0 || headerSize < shortestHeader || size < headerSize || start+headerSize > len(data) ||
		crc.CCITT16.Update(0xFFFF, data[start+5:start+headerSize]) != 0 {
		return
	}
	if start == c.next {
		c.count++
	} else {
		c.count = max(1, c.count-1)
	}
	c.next = start + size
}

// These are the names of the chunks in a DTS-HD file that the demuxer uses.
const (
	chunkFile   = "DTSHDHDR"
	chunkAudio  = "AUPR-HDR"
	chunkInfo   = "FILEINFO"
	chunkStream = "STRMDATA"
)

// probeHD examines the start of a file.
//
// Parameters:
//   - data: the first bytes.
func probeHD(data []byte) int {
	if len(data) >= len(chunkFile) && string(data[:len(chunkFile)]) == chunkFile {
		return avformat.ProbeScoreMax
	}
	return 0
}

// demuxerHD reads the stream in a DTS-HD file.
type demuxerHD struct {
	reader *avformat.Reader
	end    int64 // The position of the end of the stream.
}

// openHD reads the chunks of a DTS-HD file.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func openHD(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	const largestChunk = 1 << 61
	s := in.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.DTS}, avutil.Rational{Num: 1, Den: 90000})
	s.Parsing = avformat.ParseRaw
	r := in.Reader
	d := &demuxerHD{reader: r}
	start := int64(0)
	for {
		name := string(r.Next(8)) // It must be a different statement, because the next operation changes the buffer.
		size := r.Big64()
		if r.EOF() {
			break
		}
		if size < 4 || size > largestChunk {
			return nil, fmt.Errorf("invalid size of a DTS-HD chunk: %w", avutil.ErrInvalidData)
		}
		next := r.Tell() + int64(size)
		switch name {
		case chunkStream:
			if start, d.end = r.Tell(), next; !r.Seekable() {
				setTimeBase(s)
				return d, options.Err()
			}
		case chunkAudio:
			if err := readAudioChunk(r, s, size); err != nil {
				return nil, err
			}
		case chunkInfo:
			if data, err := r.Bytes(int64(size)); err == nil {
				in.Metadata.Set("fileinfo", cString(data))
			}
		}
		if err := r.Skip(next - r.Tell()); err != nil {
			return nil, err
		}
	}
	if d.end == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	if err := r.SeekTo(start); err != nil {
		return nil, err
	}
	setTimeBase(s)
	return d, options.Err()
}

// cString returns the text before the first zero. The last byte is never a part of the text.
//
// Parameters:
//   - data: the bytes.
func cString(data []byte) string {
	data = data[:len(data)-1]
	for i, b := range data {
		if b == 0 {
			return string(data[:i])
		}
	}
	return string(data)
}

// setTimeBase makes the sample rate the unit of the times.
//
// Parameters:
//   - s: the stream.
func setTimeBase(s *avformat.Stream) {
	if s.SampleRate > 0 {
		s.SetTimeBase(64, 1, int64(s.SampleRate))
	}
}

// readAudioChunk reads the properties of the audio.
//
// Parameters:
//   - r: the reader.
//   - s: the stream.
//   - size: the size of the chunk.
func readAudioChunk(r *avformat.Reader, s *avformat.Stream, size uint64) error {
	const leastSize = 21
	if size < leastSize {
		return fmt.Errorf("invalid size of the DTS-HD audio header: %w", avutil.ErrInvalidData)
	}
	r.Big24()
	if s.SampleRate = int(r.Big24()); s.SampleRate == 0 {
		return fmt.Errorf("invalid sample rate: %w", avutil.ErrInvalidData)
	}
	s.Duration = int64(r.Big32()) * int64(r.Big16())
	samples := int64(r.Big32())<<8 | int64(r.Byte())
	s.Layout = avutil.ChannelLayout{Channels: dca.CountChannels(uint32(r.Big16()))}
	s.InitialPadding = int(r.Big16())
	padding := int64(s.InitialPadding)
	s.TrailingPadding = int(max(s.Duration-samples-padding, 0))
	s.Start = padding
	s.TrimSamples(s.InitialPadding, samples+padding, s.Duration)
	return nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxerHD) ReadPacket(p *avcodec.Packet) error {
	const blockSize = 1024
	size := min(d.end-d.reader.Tell(), blockSize)
	if size <= 0 {
		return io.EOF
	}
	return d.reader.ReadPacket(p, int(size))
}
