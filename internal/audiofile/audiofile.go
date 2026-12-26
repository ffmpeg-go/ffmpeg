// The common parts of the demuxers and the muxers for simple audio files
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

// Package audiofile contains the common parts of the demuxers and the muxers for files that have a header, one audio stream, and then packets
// of equal size.
//
// A format gives a function that examines the start of a file, and a function that reads the header and fills a [File].
package audiofile

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// MostChannels is the largest number of channels for formats without a limit of their own.
const MostChannels = 512

// Head is the start of a file. A number after its end is zero.
type Head []byte

// Has tells if the file contains a text at a position.
//
// Parameters:
//   - position: the position.
//   - text: the text.
func (h Head) Has(position int, text string) bool {
	return len(h) >= position+len(text) && string(h[position:position+len(text)]) == text
}

// Number returns a number with 32 bits.
//
// Parameters:
//   - order: the order of the bytes.
//   - position: the position.
func (h Head) Number(order binary.ByteOrder, position int) uint32 {
	var bytes [4]byte
	copy(bytes[:], h[min(position, len(h)):])
	return order.Uint32(bytes[:])
}

// Half returns a number with 16 bits.
//
// Parameters:
//   - order: the order of the bytes.
//   - position: the position.
func (h Head) Half(order binary.ByteOrder, position int) uint16 {
	var bytes [2]byte
	copy(bytes[:], h[min(position, len(h)):])
	return order.Uint16(bytes[:])
}

// File contains the results of the function that reads the header of a format.
type File struct {
	*avformat.Reader
	In      *avformat.Input
	Options *avutil.Options
	Order   binary.ByteOrder // The order of the bytes in the header. It is little at the start.
	Format  avcodec.Parameters

	Duration int64           // The number of samples, or avutil.NoTimestamp if the header does not give it.
	Frames   int64           // The number of frames or blocks, or zero.
	Metadata avutil.Dict     // The metadata of the stream.
	AtZero   bool            // The first sample has the time zero.
	Absolute bool            // The times that the program calculates start at zero, also before it knows the first time.
	NoRate   bool            // The times of the packets have the usual time base of 90 kHz.
	TimeBase avutil.Rational // The time base. If it is zero, the times are in samples.
	WrapBits int             // The number of bits of the times.
	Entries  avformat.Index  // The index, if the header has one.
	Parsing  avformat.ParseMode

	PCM        PCMMode
	Raw        bool // The packets are only blocks of the file. The parser or the decoder finds the frames. The format has the options of [raw.Options].
	PacketSize int  // The number of bytes of a packet. If it is zero, the block size of the format is the size.
	Complete   bool // A short packet at the end of the file is not corrupt.

	ReadBlock func(p *avcodec.Packet) error // Reads a packet that is not only a block, or nil.
	SeekBlock func(s *avformat.Stream, time int64, flags avformat.SeekFlags) error
}

// PCMMode tells if a format uses the demuxer for uncompressed audio.
type PCMMode int

const (
	NotPCM     PCMMode = iota
	PCM                // The demuxer for uncompressed audio also finds the times.
	PCMPackets         // The demuxer for uncompressed audio only reads the packets.
)

// ReadExtradata reads the data that the decoder needs.
//
// Parameters:
//   - size: the number of bytes.
func (f *File) ReadExtradata(size int) (err error) {
	f.Format.Extradata, err = f.Bytes(int64(size))
	return err
}

// Int reads a number with a sign.
func (f *File) Int() int { return int(int32(f.Uint32(f.Order))) }

// Unsigned reads a number without a sign.
func (f *File) Unsigned() uint32 { return f.Uint32(f.Order) }

// ReadRate reads the sample rate.
func (f *File) ReadRate() error {
	if f.Format.SampleRate = f.Int(); f.Format.SampleRate <= 0 {
		return fmt.Errorf("the sample rate is %d: %w", f.Format.SampleRate, avutil.ErrInvalidData)
	}
	return nil
}

// SetChannels sets the number of channels. The file does not give the positions of the channels.
//
// Parameters:
//   - channels: the number of channels.
//   - most: the largest correct number.
func (f *File) SetChannels(channels, most int) error {
	if channels <= 0 || channels > most {
		return fmt.Errorf("%d channels: %w", channels, avutil.ErrInvalidData)
	}
	f.Format.Layout = avutil.ChannelLayout{Channels: channels}
	return nil
}

// SetBlock sets the size of a block.
//
// Parameters:
//   - size: the number of bytes for each channel.
func (f *File) SetBlock(size int) error {
	channels := f.Format.Layout.Channels
	if size <= 0 || size > math.MaxInt32/channels {
		return fmt.Errorf("a block has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	f.Format.BlockAlign = size * channels
	return nil
}

// DurationOf returns the number of samples in the data of the file.
//
// Parameters:
//   - start: the position of the data.
//
// The result is avutil.NoTimestamp if the size of the file is not known.
func (f *File) DurationOf(start int64) int64 {
	if !f.Seekable() || f.Size() < 0 {
		return avutil.NoTimestamp
	}
	return f.Format.SamplesIn(int(int32(f.Size() - start)))
}

// demuxer implements [avformat.Demuxer] for all formats.
type demuxer struct{ *File }

// ReadPacket implements [avformat.Demuxer].
func (d demuxer) ReadPacket(p *avcodec.Packet) error {
	if d.ReadBlock != nil {
		return d.ReadBlock(p)
	}
	size := d.PacketSize
	if size == 0 {
		size = d.Format.BlockAlign
	}
	err := d.File.ReadPacket(p, size)
	if d.Complete {
		p.Corrupt = false
	}
	return err
}

// seekableDemuxer is a demuxer for a format with its own method to find a time.
type seekableDemuxer struct{ demuxer }

// Seek implements [avformat.Seeker].
func (d seekableDemuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	return d.SeekBlock(s, time, flags)
}

// Register adds a format to the list of demuxers.
//
// Parameters:
//   - d: the description of the format, without its functions.
//   - probe: examines the start of a file. It is nil if the format has no header.
//   - open: reads the header. The reader must be at the first packet at its end.
func Register(d avformat.DemuxerDescriptor, probe func(start Head) int, open func(f *File) error) {
	if probe != nil {
		d.Probe = func(start []byte) int { return probe(start) }
	}
	d.Open = func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
		f := &File{
			Reader: in.Reader, In: in, Options: options, Order: binary.LittleEndian, Duration: avutil.NoTimestamp, Parsing: avformat.ParseNone,
			Format: avcodec.Parameters{Type: avcodec.Audio}, WrapBits: 64,
		}
		if err := open(f); err != nil {
			return nil, err
		}
		s := in.AddStream(f.Format, avutil.Rational{Num: 1, Den: 90000})
		if s.WrapBits = 33; !f.NoRate {
			base := cmp.Or(f.TimeBase, avutil.Rational{Num: 1, Den: f.Format.SampleRate})
			s.SetTimeBase(f.WrapBits, int64(base.Num), int64(base.Den))
		}
		s.Metadata.Merge(&f.Metadata)
		s.Frames, s.Entries = f.Frames, f.Entries
		if s.Duration, s.Parsing = f.Duration, f.Parsing; f.AtZero {
			s.Start = 0
		}
		if f.Absolute {
			in.SetNextTimes(s, 0)
		}
		switch {
		case f.Raw:
			return raw.New(in, s, options), nil
		case f.PCM == PCM:
			return avformat.NewPCMDemuxer(in, s), nil
		case f.PCM == PCMPackets:
			return struct{ avformat.Demuxer }{avformat.NewPCMDemuxer(in, s)}, nil
		case f.SeekBlock != nil:
			return seekableDemuxer{demuxer{f}}, nil
		}
		return demuxer{f}, nil
	}
	avformat.RegisterDemuxer(&d)
}
