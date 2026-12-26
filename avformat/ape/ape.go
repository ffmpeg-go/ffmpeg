// The demuxer for Monkey's Audio files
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

// Ported to Go from libavformat/ape.c in FFmpeg 9.1.

// Package ape reads the files of Monkey's Audio, which contain lossless audio.
package ape

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/apetag"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var little = binary.LittleEndian

const (
	signature = "MAC "

	// These are the versions of the format that the demuxer can read, multiplied by 1000.
	oldestVersion = 3800
	newestVersion = 3990
)

// These are the flags of a file before version 3.98.
const (
	flag8Bits        = 1
	flagHasPeak      = 4
	flag24Bits       = 8
	flagHasSeekCount = 16
	flagNoWaveHeader = 32
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "ape", LongName: "Monkey's Audio", Extensions: []string{"ape", "apl", "mac"}},
		Probe:      probe, Open: open,
	})
}

// frame is the position of a frame. The decoder reads numbers with 32 bits, but a frame can start at any byte.
type frame struct {
	position, size int64
	skip           uint32 // The number of bytes to ignore. Before version 3.81 it is the number of bits.
}

// demuxer reads one frame in each packet.
type demuxer struct {
	in      *avformat.Input
	header  header
	frames  []frame
	current int
}

// header has the values from the start of the file.
type header struct {
	version, compression, flags uint16
	bits, channels              uint16
	rate                        uint32
	frameBlocks, lastBlocks     uint32 // The number of samples in a frame and in the last frame.
	frames                      uint32
	seekSize                    uint32 // The number of bytes in the table with the positions of the frames.
	before                      uint32 // The number of bytes before the first frame, without the table.
	tailSize                    uint32 // The number of bytes after the last frame.
}

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if len(start) < 6 || string(start[:4]) != signature {
		return 0
	}
	if v := little.Uint16(start[4:]); v < oldestVersion || v > newestVersion {
		return avformat.ProbeScoreMax / 4
	}
	return avformat.ProbeScoreMax
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	d := &demuxer{in: in}
	start := uint32(r.Tell())
	if r.Tag() != signature {
		return nil, avutil.ErrInvalidData
	}
	h := &d.header
	h.version = r.Uint16(little)
	if h.version < oldestVersion || h.version > newestVersion {
		return nil, fmt.Errorf("the file version %d.%02d: %w", h.version/1000, h.version%1000/10, avutil.ErrUnsupported)
	}
	if h.version >= 3980 {
		h.read(r)
	} else {
		h.readOld(r)
	}
	if h.frames == 0 || r.EOF() {
		return nil, errors.New("no frames in the file")
	}
	if h.seekSize/4 < h.frames {
		return nil, fmt.Errorf("number of seek entries is less than number of frames: %d vs. %d: %w", h.seekSize/4, h.frames, avutil.ErrInvalidData)
	}
	if err := d.readFrames(start); err != nil {
		return nil, err
	}

	rate := int(int32(h.rate))
	extradata := little.AppendUint16(little.AppendUint16(little.AppendUint16(nil, h.version), h.compression), h.flags)
	s := in.AddStream(avcodec.Parameters{
		Type: avcodec.Audio, ID: "ape", Tag: avformat.MakeTag("APE "), Extradata: extradata,
		Layout: avutil.ChannelLayout{Channels: int(h.channels)}, SampleRate: rate, BitsPerCodedSample: int(h.bits),
	}, avutil.Rational{Num: 1, Den: 90000})
	s.SetTimeBase(64, 1, int64(h.rate))
	s.Frames, s.Start = int64(h.frames), 0
	s.Duration = int64(h.frames-1)*int64(h.frameBlocks) + int64(h.lastBlocks)
	for i, f := range d.frames {
		s.AddEntry(avformat.IndexEntry{Position: f.position, Time: int64(i) * int64(h.frameBlocks), Key: true})
	}
	apetag.Read(in)
	return d, nil
}

// read reads the header of a file since version 3.98.
//
// Parameters:
//   - r: the reader.
func (h *header) read(r *avformat.Reader) {
	const descriptorSize = 52
	r.Skip(2)
	size, headerSize := r.Uint32(little), r.Uint32(little)
	h.seekSize = r.Uint32(little)
	h.before = size + headerSize + r.Uint32(little)
	r.Skip(8) // The size of the audio.
	h.tailSize = r.Uint32(little)
	r.Skip(16) // The checksum.
	if size > descriptorSize {
		r.Skip(int64(size) - descriptorSize)
	}
	h.compression, h.flags = r.Uint16(little), r.Uint16(little)
	h.frameBlocks, h.lastBlocks, h.frames = r.Uint32(little), r.Uint32(little), r.Uint32(little)
	h.bits, h.channels, h.rate = r.Uint16(little), r.Uint16(little), r.Uint32(little)
}

// readOld reads the header of a file before version 3.98.
//
// Parameters:
//   - r: the reader.
func (h *header) readOld(r *avformat.Reader) {
	h.compression, h.flags, h.channels = r.Uint16(little), r.Uint16(little), r.Uint16(little)
	h.rate = r.Uint32(little)
	waveSize := r.Uint32(little)
	h.tailSize, h.frames, h.lastBlocks = r.Uint32(little), r.Uint32(little), r.Uint32(little)
	h.before = 32 + waveSize
	if h.flags&flagHasPeak != 0 {
		r.Skip(4)
		h.before += 4
	}
	h.seekSize = h.frames * 4
	if h.flags&flagHasSeekCount != 0 {
		h.seekSize = r.Uint32(little) * 4
		h.before += 4
	}
	switch {
	case h.flags&flag8Bits != 0:
		h.bits = 8
	case h.flags&flag24Bits != 0:
		h.bits = 24
	default:
		h.bits = 16
	}
	switch {
	case h.version >= 3950:
		h.frameBlocks = 73728 * 4
	case h.version >= 3900 || h.compression >= 4000:
		h.frameBlocks = 73728
	default:
		h.frameBlocks = 9216
	}
	if h.flags&flagNoWaveHeader == 0 {
		r.Skip(int64(waveSize))
	}
}

// readFrames reads the table with the positions of the frames.
//
// Parameters:
//   - start: the position of the file header.
func (d *demuxer) readFrames(start uint32) error {
	r, h := d.in.Reader, &d.header
	first := start + h.before + h.seekSize
	hasBits := h.version < 3810 // One more table gives the first bit of each frame.
	if hasBits {
		first += h.frames
	}
	d.frames = append(d.frames, frame{position: int64(first)})
	r.Skip(4)
	for i := 1; i < int(h.frames); i++ {
		position := int64(r.Uint32(little) + start)
		if r.EOF() {
			return fmt.Errorf("seektable truncated: %w", avutil.ErrInvalidData)
		}
		d.frames[i-1].size = position - d.frames[i-1].position
		d.frames = append(d.frames, frame{position: position, skip: uint32(position-int64(first)) & 3})
	}
	r.Skip(int64(h.seekSize/4 - h.frames)) // FFmpeg also skips bytes here, not entries.

	last := &d.frames[len(d.frames)-1]
	if size := r.Size(); size > 0 {
		last.size = (size - last.position - int64(h.tailSize)) &^ 3
	}
	if last.size <= 0 {
		last.size = int64(h.lastBlocks) * 8
	}
	for i := range d.frames {
		f := &d.frames[i]
		f.position -= int64(f.skip)
		f.size += int64(f.skip)
		if f.size > math.MaxInt32-3 {
			return avutil.ErrInvalidData
		}
		f.size = (f.size + 3) &^ 3
	}
	if !hasBits {
		return nil
	}
	for i := range d.frames {
		bits := r.Byte()
		if i > 0 && bits != 0 {
			d.frames[i-1].size += 4
		}
		d.frames[i].skip = d.frames[i].skip<<3 + uint32(bits)
		if r.EOF() {
			return fmt.Errorf("bittable truncated: %w", avutil.ErrInvalidData)
		}
	}
	return nil
}

// ReadPacket implements [avformat.Demuxer]. The packet starts with the number of samples and the number of bytes to ignore.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	if d.current >= len(d.frames) || r.EOF() {
		return io.EOF
	}
	f := d.frames[d.current]
	if err := r.SeekTo(f.position); err != nil {
		return err
	}
	if f.size <= 0 || f.size > math.MaxInt32-8 {
		d.current++
		return fmt.Errorf("invalid packet size: %d: %w", f.size, avutil.ErrInvalidData)
	}
	blocks := d.header.frameBlocks
	if d.current == len(d.frames)-1 {
		blocks = d.header.lastBlocks
	}
	p.SetBuffer(nil, little.AppendUint32(little.AppendUint32(nil, blocks), f.skip))
	if err := r.AppendPacket(p, int(f.size)); err != nil {
		return err
	}
	p.Corrupt = false
	p.PTS, p.Duration = int64(d.current)*int64(d.header.frameBlocks), int64(int32(blocks))
	d.current++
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
