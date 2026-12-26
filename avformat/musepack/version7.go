// The demuxer for Musepack files before version 8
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

// Ported to Go from libavformat/mpc.c in FFmpeg 9.1.

// Package musepack reads Musepack files of the versions 7 and 8.
package musepack

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/apetag"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var little = binary.LittleEndian

// frameSize is the number of samples in a frame.
const frameSize = 1152

// sampleRates lists the sample rates of both versions.
var sampleRates = []int{44100, 48000, 37800, 32000}

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mpc", LongName: "Musepack", Extensions: []string{"mpc"}},
		Probe:      probe7, Open: open7,
	})
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mpc8", LongName: "Musepack SV8"}, Probe: probe8, Open: open8,
	})
}

// place is the position of a frame. Frames do not start at a byte.
type place struct {
	position int64
	bit      int
}

// demuxer7 reads files of version 7. The file has no table with the positions of the frames.
type demuxer7 struct {
	in      *avformat.Input
	stream  *avformat.Stream
	count   int64 // The number of frames, or zero if it is not known.
	current int64
	next    int64   // The frame at the position of the reader.
	bit     int     // The first bit of this frame.
	places  []place // The positions of the frames that the program read.
}

// probe7 implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe7(start []byte) int {
	if len(start) >= 4 && string(start[:3]) == "MP+" && (start[3] == 0x17 || start[3] == 7) {
		return avformat.ProbeScoreMax
	}
	return 0
}

// open7 implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
func open7(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	if string(r.Next(3)) != "MP+" {
		return nil, fmt.Errorf("not a Musepack file: %w", avutil.ErrInvalidData)
	}
	if version := r.Byte(); version != 7 && version != 0x17 {
		return nil, fmt.Errorf("can demux Musepack SV7, got version %02X: %w", version, avutil.ErrInvalidData)
	}
	d := &demuxer7{in: in, count: int64(r.Uint32(little)), bit: 8}
	if d.count*16 >= math.MaxUint32 {
		return nil, fmt.Errorf("too many frames, seeking is not possible: %w", avutil.ErrInvalidData)
	}
	if d.count == 0 {
		in.Warn("Container reports no frames")
	}
	extradata, err := r.Bytes(16)
	if err != nil {
		return nil, err
	}
	rate := sampleRates[extradata[2]&3]
	d.stream = in.AddStream(avcodec.Parameters{
		Type: avcodec.Audio, ID: "musepack7", Extradata: extradata, SampleRate: rate, Layout: avutil.Stereo, BitsPerCodedSample: 16,
	}, avutil.Rational{Num: 1, Den: 90000})
	d.stream.SetTimeBase(32, frameSize, int64(rate))
	d.stream.Start, d.stream.Duration = 0, d.count
	apetag.Read(in)
	if in.Metadata.Len() == 0 {
		id3.ReadOld(in)
	}
	return d, nil
}

// ReadPacket implements [avformat.Demuxer]. The packet starts with 4 bytes: the first bit of the frame, a mark for the last
// frame, and two zero bytes.
func (d *demuxer7) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	if d.current >= d.count && d.count != 0 {
		return io.EOF
	}
	if d.current != d.next {
		if d.current >= int64(len(d.places)) {
			return avutil.ErrInvalidData
		}
		at := d.places[d.current]
		if err := r.SeekTo(at.position); err != nil {
			return err
		}
		d.bit = at.bit
	}
	frame := d.current
	d.current++
	d.next = d.current

	// The size of the frame has 20 bits. The bits are in groups of 32 bits with the lowest byte first.
	const sizeBits = 20
	position := r.Tell()
	bits := uint64(r.Uint32(little)) << 32
	if d.bit > 32-sizeBits {
		bits |= uint64(r.Uint32(little))
	}
	size := int(bits >> (64 - sizeBits - d.bit) & (1<<sizeBits - 1))
	first := d.bit + sizeBits
	if err := r.SeekTo(position); err != nil {
		return err
	}
	bytes := (size + first + 31) / 32 * 4
	if frame == int64(len(d.places)) && d.count != 0 {
		d.places = append(d.places, place{position, d.bit})
		d.stream.AddEntry(avformat.IndexEntry{Position: frame, Time: frame, Size: bytes, Key: true})
	}
	d.bit = (first + size) % 32

	isLast := byte(0)
	if d.current > d.count && d.count != 0 {
		isLast = 1
	}
	p.SetBuffer(nil, []byte{byte(first), isLast, 0, 0})
	p.PTS = frame
	err := r.AppendPacket(p, bytes)
	if d.bit != 0 {
		r.SeekTo(r.Tell() - 4) // The next frame starts in the last group.
	}
	if err == nil && p.Corrupt {
		return avutil.ErrInvalidData
	}
	return err
}

// Seek implements [avformat.Seeker]. If the program does not know the position of the frame, it reads all frames before it.
func (d *demuxer7) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	const delay = 32 // The decoder needs some frames before the correct one.
	early := time - delay
	i := s.Entries.Search(max(early, 0), flags)
	if i >= 0 && s.Entries[len(s.Entries)-1].Time >= early {
		d.current = s.Entries[i].Position
		return nil
	}
	if time < 0 || time >= d.count {
		return errors.New("the time is not in the file")
	}
	current := d.current
	if len(d.places) > 0 {
		d.current = int64(len(d.places)) - 1
	}
	for d.current < early {
		var p avcodec.Packet
		if err := d.ReadPacket(&p); err != nil {
			d.current = current
			return err
		}
		p.Release()
	}
	return nil
}
