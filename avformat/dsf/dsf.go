// The demuxer for DSF files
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

// Ported to Go from libavformat/dsfdec.c in FFmpeg 9.1.

// Package dsf reads DSF files, which contain Direct Stream Digital (DSD) audio.
package dsf

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var little = binary.LittleEndian

// These are the sizes of the chunks before the samples.
const (
	fileSize   = 28
	formatSize = 52
	dataSize   = 12 // Without the samples.
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "dsf", LongName: "DSD Stream File (DSF)"},
		GenericIndex: true, NoByteSeek: true, Probe: probe, Open: open,
	})
}

// layouts lists the masks of the channels for each type of channels in the file.
var layouts = []uint64{0, 0x4, 0x3, 0x7, 0x33, 0x107, 0x37, 0x3F}

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if len(start) < 12 || string(start[:4]) != "DSD " || little.Uint64(start[4:]) != fileSize {
		return 0
	}
	return avformat.ProbeScoreMax
}

// demuxer reads one block of all channels in each packet.
type demuxer struct {
	in        *avformat.Input
	stream    *avformat.Stream
	start     int64  // The position of the first sample.
	end       uint64 // The position after the last block.
	size      uint64 // The number of bytes in all blocks.
	audioSize uint64 // The number of bytes that contain audio. The last block is not always full.
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	r.Skip(4)
	if r.Uint64(little) != fileSize {
		return nil, avutil.ErrInvalidData
	}
	d := &demuxer{in: in, stream: in.AddStream(avcodec.Parameters{Type: avcodec.Audio}, avutil.Rational{Num: 1, Den: 90000})}
	r.Skip(8) // The size of the file.
	if tag := r.Uint64(little); r.Seekable() {
		if tag <= math.MaxInt64 && r.SeekTo(int64(tag)) == nil {
			t := id3.Read(in, "ID3")
			in.Metadata.AddAll(&t.Metadata)
			t.Privates = nil // As in FFmpeg, ignore them.
			t.Apply(in)
		}
		if err := r.SeekTo(fileSize); err != nil {
			return nil, err
		}
	}
	if err := d.readFormat(r); err != nil {
		return nil, err
	}
	d.end = uint64(r.Tell())
	if r.Tag() != "data" {
		return nil, avutil.ErrInvalidData
	}
	size := r.Uint64(little)
	d.size, d.end, d.start = size-dataSize, d.end+size, r.Tell()
	return d, nil
}

// readFormat reads the chunk with the format.
//
// Parameters:
//   - r: the reader.
func (d *demuxer) readFormat(r *avformat.Reader) error {
	s := d.stream
	if r.Tag() != "fmt " || r.Uint64(little) != formatSize {
		return avutil.ErrInvalidData
	}
	if version, format := r.Uint32(little), r.Uint32(little); version != 1 || format != 0 {
		return fmt.Errorf("unknown format version %d or format id %d: %w", version, format, avutil.ErrInvalidData)
	}
	kind, channels := r.Uint32(little), int(int32(r.Uint32(little)))
	if kind > 0 && int(kind) < len(layouts) {
		if s.Layout = avutil.LayoutFromMask(layouts[kind]); s.Layout.Channels != channels {
			return errors.New("channel count mismatch")
		}
	} else {
		d.in.Warn(fmt.Sprintf("channel type %d", kind))
		s.Layout.Channels = channels
	}
	if channels <= 0 {
		return avutil.ErrInvalidData
	}
	s.SampleRate = int(r.Uint32(little) / 8)
	switch bits := r.Uint32(little); bits {
	case 1:
		s.ID = "dsd_lsbf_planar"
	case 8:
		s.ID = "dsd_msbf_planar"
	default:
		return fmt.Errorf("unknown most significant bit: %w", avutil.ErrInvalidData)
	}
	d.audioSize = r.Uint64(little) / 8 * uint64(channels)
	block := int(int32(r.Uint32(little)))
	if block > math.MaxInt32/channels || block <= 0 {
		return fmt.Errorf("block_align invalid: %w", avutil.ErrInvalidData)
	}
	s.BlockAlign = block * channels
	s.BitRate = int64(channels) * 8 * int64(s.SampleRate)
	s.SetTimeBase(64, 1, int64(s.SampleRate))
	r.Skip(4)
	return nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r, block, channels := d.in.Reader, uint64(d.stream.BlockAlign), int64(d.stream.Layout.Channels)
	position := r.Tell()
	if uint64(position) >= d.end {
		return io.EOF
	}
	time := (position - d.start) / channels
	if d.size > d.audioSize && uint64(position) == d.end-block {
		if err := d.readLast(p, position); err != nil {
			return err
		}
		p.PTS, p.Position = time, position
		return nil
	}
	if err := r.ReadPacket(p, int(min(d.end-uint64(position), block))); err != nil {
		return err
	}
	p.PTS, p.Duration = time, int64(block)/channels
	return nil
}

// readLast reads the last block. The end of the data of each channel is not audio.
//
// Parameters:
//   - p: the packet.
//   - position: the position of the block.
func (d *demuxer) readLast(p *avcodec.Packet, position int64) error {
	r, channels := d.in.Reader, int64(d.stream.Layout.Channels)
	before := position - d.start
	size := int64(d.audioSize) - before
	unused := int64(d.size) - before - size
	if size <= 0 || unused <= 0 {
		return avutil.ErrInvalidData
	}
	data := make([]byte, 0, size)
	for range channels {
		part := r.Next(int(size / channels))
		if int64(len(part)) < size/channels {
			return io.EOF
		}
		data = append(data, part...)
		r.Skip(unused / channels)
	}
	p.SetBuffer(nil, data[:size])
	p.Duration = size / channels
	return nil
}
