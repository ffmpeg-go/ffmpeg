// The demuxer for the files of portable players of Sony
// Copyright (c) 2008 Maxim Poliakovski
// Copyright (c) 2008 Benjamin Larsson
// Copyright (c) 2011 David Goldwich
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

// Ported to Go from libavformat/omadec.c and libavformat/oma.c in FFmpeg 9.1.

// Package oma reads and writes the audio files of Sony OpenMG. Portable players and MiniDisc recorders use them.
//
// A file has a tag that is almost equal to an ID3v2 tag, a header with the format of the audio, and packets of equal size. The
// packets can be encrypted.
package oma

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	tagMagic   = "ea3" // The start of the tag.
	headerSize = 96    // The size of the header after the tag.
)

// These are the numbers of the codecs in a file.
const (
	atrac3         = 0
	atrac3Plus     = 1
	aac            = 2
	mp3            = 3
	pcm            = 4
	atrac3PlusLoss = 33 // ATRAC3+ Advanced Lossless.
	atrac3Loss     = 34 // ATRAC3 Advanced Lossless.
)

const losslessATRAC3 avcodec.ID = "atrac3al"

var codecs = avformat.TagTables{{
	{ID: "atrac3", Tag: atrac3}, {ID: "atrac3p", Tag: atrac3Plus}, {ID: avcodec.AAC, Tag: aac}, {ID: avcodec.MP3, Tag: mp3},
	{ID: "pcm_s16be", Tag: pcm}, {ID: "atrac3pal", Tag: atrac3PlusLoss}, {ID: losslessATRAC3, Tag: atrac3Loss},
}}

// rates lists the sample rates. The position is the number in the file, and zero is not correct.
var rates = [8]int{32000, 44100, 48000, 88200, 96000}

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "oma", LongName: "Sony OpenMG audio", Extensions: []string{"oma", "omg", "aa3"}},
		Probe:      probe, GenericIndex: true, Open: open,
	})
}

// isHeader tells if the bytes are the start of the header after the tag.
//
// Parameters:
//   - b: the bytes.
func isHeader(b []byte) bool {
	return len(b) > 5 && string(b[:3]) == "EA3" && b[4] == 0 && b[5] == headerSize
}

func probe(start []byte) int {
	size := 0
	if id3.Match(start, tagMagic) {
		size = id3.Size(start)
	}
	if len(start) < size+5 {
		if size > 0 {
			return avformat.ProbeScoreExtension / 2
		}
		return 0
	}
	if isHeader(start[size:]) {
		return avformat.ProbeScoreMax
	}
	return 0
}

// demuxer reads packets of equal size.
type demuxer struct {
	*avformat.PCMDemuxer
	key *decrypter // It is nil if the file is not encrypted.
}

func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	tag := id3.Read(in, tagMagic)
	in.Metadata.Merge(&tag.Metadata)
	(&id3.Tag{Chapters: tag.Chapters}).Apply(in)
	header, err := in.Reader.Bytes(headerSize)
	if err != nil || !isHeader(header) {
		return nil, fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	}
	var key *decrypter
	if id := int16(binary.BigEndian.Uint16(header[6:])); id != -1 && id != -128 {
		in.Warn("File is encrypted")
		if key, err = newDecrypter(in, tag.Objects, header); err != nil {
			return nil, err
		}
	}
	s, err := addStream(in, header)
	if err != nil {
		return nil, err
	}
	if s.ID == losslessATRAC3 || s.ID == "atrac3pal" {
		return &losslessDemuxer{in}, nil
	}
	return &demuxer{avformat.NewPCMDemuxer(in, s), key}, nil
}

// channelLayouts lists the channels for the numbers in ATRAC3+ files, from 1.
var channelLayouts = [7]string{"mono", "stereo", "3.0", "4.0", "5.1", "6.1(back)", "7.1"}

// addStream adds the stream that the header describes.
//
// Parameters:
//   - in: the input.
//   - header: the header.
func addStream(in *avformat.Input, header []byte) (*avformat.Stream, error) {
	fields := binary.BigEndian.Uint32(header[32:])
	code := fields >> 24
	rate, size := rates[fields>>13&7], int(fields&0x3FF)*8
	p := avcodec.Parameters{
		Type: avcodec.Audio, ID: codecs.Codec(code), Tag: code, SampleRate: 44100, Layout: avutil.DefaultLayout(2),
	}
	parsing := avformat.ParseNone
	switch code {
	case atrac3:
		if rate == 0 {
			return nil, fmt.Errorf("the sample rate is not known: %w", avutil.ErrInvalidData)
		}
		if rate != p.SampleRate {
			in.Warn(fmt.Sprintf("the sample rate %d is not usual for ATRAC3", rate))
		}
		joint := byte(fields >> 17 & 1)
		p.SampleRate, p.BlockAlign, p.BitRate = rate, size, int64(int32(rate*size)/(1024/8))
		// This is the extradata of a WAV file.
		p.Extradata = append(binary.LittleEndian.AppendUint32([]byte{1, 0}, uint32(rate)), joint, 0, joint, 0, 1, 0, 0, 0)
	case atrac3Plus:
		channels := fields >> 10 & 7
		if channels == 0 || rate == 0 {
			return nil, fmt.Errorf("the sample rate or the channels are not known: %w", avutil.ErrInvalidData)
		}
		layout, err := avutil.ParseLayout(channelLayouts[channels-1])
		if err != nil {
			return nil, err
		}
		size += 8
		p.SampleRate, p.Layout, p.BlockAlign, p.BitRate = rate, layout, size, int64(int32(rate*size)/(2048/8))
	case aac, mp3:
		p.SampleRate, p.Layout, p.BlockAlign = 0, avutil.ChannelLayout{}, 1024
		parsing = avformat.ParseRaw
	case pcm:
		p.BlockAlign, p.BitRate, p.BitsPerCodedSample = 1024, 32*int64(p.SampleRate), p.ID.BitsPerSample()
	case atrac3Loss, atrac3PlusLoss:
		p.BlockAlign = 4096
	default:
		return nil, fmt.Errorf("the codec with the number %d is not supported", code)
	}
	s := in.AddStream(p, avutil.Rational{Num: 1, Den: 90000})
	if s.Start, s.Parsing = 0, parsing; p.SampleRate != 0 {
		s.SetTimeBase(64, 1, int64(p.SampleRate))
	}
	return s, nil
}

// ReadPacket implements [avformat.Demuxer]. The position of a packet gives its time.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	s, r := d.Stream, d.In.Reader
	position, size := r.Tell(), s.BlockAlign
	if err := r.ReadPacket(p, size); err != nil {
		return err
	}
	if size == 0 { // The header of ATRAC3 can give an incorrect size.
		p.Release()
		return io.EOF
	}
	if byteRate := int64(int32(s.BitRate) >> 3); byteRate > 0 && position >= d.DataStart {
		time := avutil.Rescale(position-d.DataStart, int64(s.TimeBase.Den), byteRate*int64(s.TimeBase.Num), avutil.RoundNearest)
		p.PTS, p.DTS = time, time
	}
	if d.key != nil {
		if len(p.Data) == size {
			d.key.decrypt(p.Data)
		} else {
			d.key.last = [desBlock]byte{}
		}
	}
	return nil
}

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	err := d.PCMDemuxer.Seek(s, time, flags)
	if d.key == nil {
		return err
	}
	// The encrypted data before the packet is necessary to decrypt it.
	r := d.In.Reader
	d.key.last = [desBlock]byte{}
	if err != nil || r.Tell() < d.DataStart {
		return err
	}
	if err := r.SeekTo(r.Tell() - desBlock); err != nil {
		return err
	}
	last, err := r.Bytes(desBlock)
	copy(d.key.last[:], last)
	return err
}

// losslessDemuxer reads files with a header for each packet.
type losslessDemuxer struct{ in *avformat.Input }

// ReadPacket implements [avformat.Demuxer].
func (d *losslessDemuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	if r.EOF() {
		return io.EOF
	}
	position := r.Tell()
	switch r.Big24() {
	case 0:
		return io.EOF
	case 'B'<<16 | 'L'<<8 | 'K':
	default:
		return fmt.Errorf("the header of a packet is not correct: %w", avutil.ErrInvalidData)
	}
	r.Skip(1)
	size := int(r.Big16())
	r.Skip(2)
	number := int64(int32(r.Big32()))
	r.Skip(12)
	if err := r.ReadPacket(p, size); err != nil {
		return err
	}
	samples := int64(2048)
	if d.in.Streams[0].ID == losslessATRAC3 {
		samples = 1024
	}
	p.Position, p.PTS, p.Duration = position, number*samples, samples
	return nil
}

// Seek implements [avformat.Seeker].
func (d *losslessDemuxer) Seek(*avformat.Stream, int64, avformat.SeekFlags) error {
	return errors.New("the format cannot go to a time")
}
