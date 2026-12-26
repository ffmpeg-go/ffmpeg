// The demuxer and the muxer for VOC files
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

// Ported to Go from libavformat/vocdec.c, libavformat/voc_packet.c, libavformat/vocenc.c and libavformat/voc.c in FFmpeg 9.1.

// Package voc reads and writes the VOC files of Creative Labs, which contain blocks of audio.
package voc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var little = binary.LittleEndian

const (
	signature  = "Creative Voice File\x1A"
	headerSize = 26
	version    = 0x0114

	packetSize = 2048 // The largest number of bytes in a packet.
)

// These are the types of the blocks.
const (
	blockEnd      = 0
	blockVoice    = 1
	blockContinue = 2
	blockExtended = 8 // The number of channels and the rate for the next block.
	blockNewVoice = 9
)

// tags lists the codes of the codecs.
var tags = avformat.ParseTags(`
pcm_u8: 0x0
adpcm_sbpro_4: 0x1
adpcm_sbpro_3: 0x2
adpcm_sbpro_2: 0x3
pcm_s16le: 0x4
pcm_alaw: 0x6
pcm_mulaw: 0x7
adpcm_ct: 0x200
`)

func init() {
	d := avformat.Descriptor{Name: "voc", LongName: "Creative Voice"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, Probe: probe, Open: open})
	d.Extensions = []string{"voc"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, AudioCodec: avcodec.PCMS16LE, Tags: avformat.TagTables{tags}, NoTimestamps: true, New: newMuxer,
	})
}

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if len(start) < headerSize || string(start[:len(signature)]) != signature {
		return 0
	}
	if ^little.Uint16(start[22:])+0x1234 != little.Uint16(start[24:]) {
		return 10
	}
	return avformat.ProbeScoreMax
}

// Blocks reads blocks of audio. The format of the audio is in the first block. Some formats for the videos of games contain
// such blocks.
type Blocks struct {
	in   *avformat.Input
	left int // The number of bytes in the block that the program did not read.
	time int64
}

// NewBlocks makes a reader for blocks.
//
// Parameters:
//   - in: the input.
func NewBlocks(in *avformat.Input) *Blocks { return &Blocks{in: in} }

// demuxer reads the blocks of a file.
type demuxer struct {
	*Blocks
	stream *avformat.Stream // Nil before the first packet.
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	r.Skip(int64(len(signature)))
	if size := r.Uint16(little); size != headerSize {
		return nil, fmt.Errorf("unknown header size %d: %w", size, avutil.ErrUnsupported)
	}
	r.Skip(4) // The version and the checksum.
	in.NoHeader = true
	return &demuxer{Blocks: NewBlocks(in)}, nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	if d.stream == nil {
		d.stream = d.in.AddStream(avcodec.Parameters{Type: avcodec.Audio}, avutil.Rational{Num: 1, Den: 90000})
	}
	return d.Blocks.ReadPacket(p, d.stream, 0)
}

// ReadPacket reads a packet and sets the format of the stream.
//
// Parameters:
//   - p: receives the packet.
//   - s: the stream.
//   - most: the largest number of bytes to read, with the headers of the blocks. If it is zero or too small, the function uses the
//     usual size of a packet.
func (d *Blocks) ReadPacket(p *avcodec.Packet, s *avformat.Stream, most int) error {
	r := d.in.Reader
	s.AddEntry(avformat.IndexEntry{Position: r.Tell(), Time: d.time, Size: d.left, Key: true})
	start := r.Tell()
	code, err := d.findSamples(s)
	if err != nil {
		return err
	}
	if s.SampleRate <= 0 {
		return fmt.Errorf("invalid sample rate %d: %w", s.SampleRate, avutil.ErrInvalidData)
	}
	if code >= 0 {
		id := avformat.TagTables{tags}.Codec(uint32(code))
		if s.ID == avcodec.None {
			s.ID = id
		} else if s.ID != id {
			d.in.Warn("Ignoring mid-stream change in audio codec")
		}
		if s.ID == avcodec.None {
			return errors.New("unknown codec tag")
		}
	}
	s.BitRate = int64(s.SampleRate) * int64(s.Layout.Channels) * int64(s.BitsPerCodedSample)

	if most -= int(r.Tell() - start); most <= 0 {
		most = packetSize
	}
	size := min(d.left, most)
	d.left -= size
	if err := r.ReadPacket(p, size); err != nil {
		return err
	}
	p.PTS, p.DTS = d.time, d.time
	if duration := s.SamplesIn(size); duration > 0 && d.time != avutil.NoTimestamp {
		d.time += duration
	} else {
		d.time = avutil.NoTimestamp
	}
	return nil
}

// findSamples reads blocks until one contains samples.
//
// Parameters:
//   - s: the stream.
//
// The result is the code of the codec, or -1 if there is none.
func (d *Blocks) findSamples(s *avformat.Stream) (code int, err error) {
	r := d.in.Reader
	code = -1
	rate, channels := 0, 1 // The values from the last extended block.
	for d.left == 0 {
		kind := r.Byte()
		if kind == blockEnd {
			return code, io.EOF
		}
		d.left = int(r.Uint16(little)) | int(r.Byte())<<16
		if d.left == 0 {
			// The program that made the file did not know the size.
			if !r.Seekable() {
				return code, fmt.Errorf("a block without a size: %w", avutil.ErrUnsupported)
			}
			left := r.Size() - r.Tell()
			if left > math.MaxInt32 {
				return code, avutil.ErrInvalidData
			}
			d.left = int(left)
		}
		switch kind {
		case blockVoice:
			if d.left < 2 {
				d.left = 0
				return code, avutil.ErrInvalidData
			}
			divisor := 256 - int(r.Byte())
			if s.SampleRate == 0 {
				if rate == 0 {
					rate = 1000000 / divisor
				}
				s.SampleRate, s.Layout.Channels = rate, channels
				s.SetTimeBase(64, 1, int64(rate))
				s.BitsPerCodedSample = s.ID.BitsPerSample()
			}
			code = int(r.Byte())
			d.left -= 2
			channels = 1
		case blockContinue:
		case blockExtended:
			divisor := 65536 - int(r.Uint16(little))
			r.Skip(1)
			channels = int(r.Byte()) + 1
			rate = 256000000 / (channels * divisor)
			d.left = 0
		case blockNewVoice:
			if d.left < 12 {
				d.left = 0
				return code, avutil.ErrInvalidData
			}
			if s.SampleRate == 0 {
				s.SampleRate = int(int32(r.Uint32(little)))
				s.SetTimeBase(64, 1, int64(s.SampleRate))
				s.BitsPerCodedSample = int(r.Byte())
				channels = int(r.Byte())
				s.Layout.Channels = channels
			} else {
				r.Skip(6)
			}
			code = int(r.Uint16(little))
			r.Skip(4)
			d.left -= 12
		default:
			r.Skip(int64(d.left))
			d.left = 0
		}
	}
	return code, nil
}

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	count := len(s.Entries)
	if i := s.Entries.Search(time, flags); i >= 0 && i < count-1 {
		e := s.Entries[i]
		d.time, d.left = e.Time, e.Size
		return d.in.Reader.SeekTo(e.Position)
	}
	if count > 0 && s.Entries[0].Time <= time {
		// The general method starts at the last entry.
		e := s.Entries[count-1]
		d.time, d.left = e.Time, e.Size
	}
	return errors.New("the time is not in the index")
}

// muxer writes one block for each packet.
type muxer struct {
	out     *avformat.Output
	started bool // The file has a block with the format.
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	if len(out.Streams) != 1 || out.Streams[0].Type != avcodec.Audio {
		return nil, fmt.Errorf("a VOC file has one audio stream: %w", avutil.ErrUnsupported)
	}
	return &muxer{out: out}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	s := m.out.Streams[0]
	tag, found := m.out.Format.Tags.Tag(s.ID)
	if !found {
		return errors.New("unsupported codec")
	}
	s.Tag = tag
	w := m.out.Writer
	w.WriteString(signature)
	w.Uint16(headerSize)
	w.Uint16(version)
	w.Uint16(0x1234 - version - 1)
	return nil
}

// startBlock writes the header of a block.
//
// Parameters:
//   - kind: the type of the block.
//   - size: the number of bytes after the header.
func (m *muxer) startBlock(kind byte, size int) {
	w := m.out.Writer
	w.Byte(kind)
	w.Uint16(uint16(size))
	w.Byte(byte(size >> 16))
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	w, s := m.out.Writer, m.out.Streams[0]
	rate, channels := s.SampleRate, s.Layout.Channels
	switch {
	case m.started:
		m.startBlock(blockContinue, len(p.Data))
	case s.Tag > 3:
		m.startBlock(blockNewVoice, len(p.Data)+12)
		w.Uint32(uint32(rate))
		w.Byte(byte(s.BitsPerCodedSample))
		w.Byte(byte(channels))
		w.Uint16(uint16(s.Tag))
		w.Uint32(0)
	default:
		if channels > 1 {
			m.startBlock(blockExtended, 4)
			all := rate * channels
			w.Uint16(uint16(65536 - (256000000+all/2)/all))
			w.Byte(byte(s.Tag))
			w.Byte(byte(channels - 1))
		}
		m.startBlock(blockVoice, len(p.Data)+2)
		w.Byte(byte(256 - (1000000+rate/2)/rate))
		w.Byte(byte(s.Tag))
	}
	m.started = true
	w.Write(p.Data)
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	m.out.Writer.Byte(blockEnd)
	return nil
}
