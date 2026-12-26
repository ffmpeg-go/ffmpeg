// The demuxer and the muxer for TTA files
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

// Ported to Go from libavformat/tta.c and libavformat/ttaenc.c in FFmpeg 9.1.

// Package tta reads and writes TTA (True Audio) files, which contain lossless audio.
package tta

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/apetag"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var little = binary.LittleEndian

const (
	signature  = "TTA1"
	headerSize = 22 // The last 4 bytes are the checksum.
)

func init() {
	d := avformat.Descriptor{Name: "tta", LongName: "TTA (True Audio)", Extensions: []string{"tta"}}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, Probe: probe, Open: id3.WithTags(open)})
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, AudioCodec: "tta", OnlyUsualCodecs: true, OneStreamPerType: true, New: newMuxer,
	})
}

// frameSize returns the number of samples in a frame. The duration of a frame is a little more than one second.
//
// Parameters:
//   - rate: the sample rate.
func frameSize(rate int) int { return rate * 256 / 245 }

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if len(start) < 14 || string(start[:4]) != signature {
		return 0
	}
	format, channels, bits := little.Uint16(start[4:]), little.Uint16(start[6:]), little.Uint16(start[8:])
	if format != 1 && format != 2 || channels == 0 || bits == 0 || little.Uint32(start[10:]) == 0 {
		return 0
	}
	return avformat.ProbeScoreExtension + 30
}

// demuxer reads one frame in each packet.
type demuxer struct {
	in              *avformat.Input
	stream          *avformat.Stream
	current, frames int
	size, lastSize  int // The number of samples in a frame and in the last frame.
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	id3.ReadOld(in)
	header, err := r.Bytes(headerSize)
	if err != nil {
		return nil, err
	}
	if string(header[:4]) != signature {
		return nil, avutil.ErrInvalidData
	}
	rate, samples := int(int32(little.Uint32(header[10:]))), little.Uint32(header[14:])
	if rate <= 0 || rate > 1000000 {
		return nil, fmt.Errorf("nonsense samplerate: %w", avutil.ErrInvalidData)
	}
	if samples == 0 {
		return nil, fmt.Errorf("invalid number of samples: %w", avutil.ErrInvalidData)
	}
	checks := in.Detection&avformat.DetectChecksums != 0
	if checks && crc32.ChecksumIEEE(header[:headerSize-4]) != little.Uint32(header[headerSize-4:]) {
		return nil, fmt.Errorf("header CRC error: %w", avutil.ErrInvalidData)
	}

	d := &demuxer{in: in, size: frameSize(rate)}
	d.frames = int((int64(samples) + int64(d.size) - 1) / int64(d.size))
	d.lastSize = int(int64(samples) - int64(d.frames-1)*int64(d.size))
	if d.frames >= (math.MaxInt32-4)/4 {
		return nil, fmt.Errorf("the number of frames %d is invalid: %w", d.frames, avutil.ErrInvalidData)
	}
	d.stream = in.AddStream(avcodec.Parameters{
		Type: avcodec.Audio, ID: "tta", Extradata: header, SampleRate: rate,
		Layout:             avutil.ChannelLayout{Channels: int(little.Uint16(header[6:]))},
		BitsPerCodedSample: int(little.Uint16(header[8:])),
	}, avutil.Rational{Num: 1, Den: rate})
	d.stream.Start, d.stream.Duration = 0, int64(samples)
	if err := d.readTable(checks); err != nil {
		return nil, err
	}
	apetag.Read(in)
	return d, nil
}

// readTable reads the table with the sizes of the frames.
//
// Parameters:
//   - checks: true to examine the checksum of the table.
func (d *demuxer) readTable(checks bool) error {
	r := d.in.Reader
	position := r.Tell() + int64(d.frames)*4 + 4
	checksum := uint32(0)
	for i := range d.frames {
		var entry [4]byte
		if r.Read(entry[:]) < len(entry) {
			return avutil.ErrInvalidData
		}
		size := little.Uint32(entry[:])
		if d.stream.AddEntry(avformat.IndexEntry{Position: position, Time: int64(i) * int64(d.size), Size: int(int32(size)), Key: true}) < 0 {
			return avutil.ErrInvalidData
		}
		checksum = crc32.Update(checksum, crc32.IEEETable, entry[:])
		position += int64(size)
	}
	if r.Uint32(little) != checksum && checks {
		return fmt.Errorf("seek table CRC error: %w", avutil.ErrInvalidData)
	}
	return nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	if d.current >= d.frames {
		return io.EOF
	}
	if len(d.stream.Entries) < d.frames {
		return fmt.Errorf("an index entry disappeared: %w", avutil.ErrInvalidData)
	}
	e := d.stream.Entries[d.current]
	d.current++
	if e.Size < 0 {
		return avutil.ErrInvalidData
	}
	if err := d.in.Reader.ReadPacket(p, e.Size); err != nil {
		return err
	}
	p.DTS, p.Duration = e.Time, int64(d.size)
	if d.current == d.frames {
		p.Duration = int64(d.lastSize)
	}
	return nil
}

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	i, err := d.in.SeekIndex(s, time, flags)
	if err == nil {
		d.current = i
	}
	return err
}

// muxer keeps all packets until the end, because the table with their sizes is before them.
type muxer struct {
	out      *avformat.Output
	table    []byte
	data     []byte
	samples  uint32
	size     int64 // The number of samples in a frame.
	complete bool  // The muxer got the last frame.
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	s := out.Streams[0]
	if s.Extradata != nil && len(s.Extradata) < headerSize {
		return nil, fmt.Errorf("invalid TTA extradata: %w", avutil.ErrInvalidData)
	}
	if s.SampleRate > 0x7FFFFF {
		return nil, errors.New("sample rate too large")
	}
	s.TimeBase = avutil.Rational{Num: 1, Den: s.SampleRate}
	return &muxer{out: out, size: int64(frameSize(s.SampleRate))}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error { return nil }

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	m.table = little.AppendUint32(m.table, uint32(len(p.Data)))
	m.data = append(m.data, p.Data...)
	m.samples += uint32(p.Duration)
	if p.Duration != m.size {
		if m.complete {
			return fmt.Errorf("invalid frame durations: %w", avutil.ErrInvalidData)
		}
		m.complete = true
	}
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	w, s := m.out.Writer, m.out.Streams[0]
	format, bits := uint16(1), uint16(s.BitsPerRawSample)
	if s.Extradata != nil {
		format = little.Uint16(s.Extradata[4:])
		if bits == 0 { // Only a decoder sets the number, from the same field.
			bits = little.Uint16(s.Extradata[8:])
		}
	}
	header := []byte(signature)
	for _, v := range []uint16{format, uint16(s.Layout.Channels), bits} {
		header = little.AppendUint16(header, v)
	}
	header = little.AppendUint32(little.AppendUint32(header, uint32(s.SampleRate)), m.samples)
	for _, part := range [][]byte{header, m.table} {
		w.Write(part)
		w.Uint32(crc32.ChecksumIEEE(part))
	}
	w.Write(m.data)
	apetag.Write(m.out)
	return nil
}
