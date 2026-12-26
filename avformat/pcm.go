// PCM common functions
// Copyright (c) 2003 Fabrice Bellard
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

// Ported to Go from libavformat/pcm.c in FFmpeg 9.1.

package avformat

import (
	"errors"
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// pcmPacketsPerSecond is the smallest number of packets for one second of audio.
const pcmPacketsPerSecond = 10

// PCMDemuxer reads audio in which each block of samples has the same size. Demuxers for such formats can embed
// it. It implements [Demuxer] and [Seeker].
type PCMDemuxer struct {
	In         *Input
	Stream     *Stream
	DataStart  int64 // The position of the first sample in the file.
	PacketSize int   // The number of bytes in a packet. If it is zero, the format of the stream gives the size.
}

// NewPCMDemuxer makes a demuxer for the samples from the current position of the reader.
//
// Parameters:
//   - in: the input.
//   - stream: the stream. Its field BlockAlign must be correct.
func NewPCMDemuxer(in *Input, stream *Stream) *PCMDemuxer {
	return &PCMDemuxer{In: in, Stream: stream, DataStart: in.Reader.Tell()}
}

// PCMPacketSize returns a good size for the packets. The number of blocks in a packet is a power of two.
// If the size of a block is not known, the result is only a usual size for a packet.
//
// Parameters:
//   - p: the format of the stream.
func PCMPacketSize(p *avcodec.Parameters) int {
	if p.BlockAlign <= 0 {
		return 4096
	}
	most := int64(math.MaxInt32 / p.BlockAlign)
	bitRate := p.BitRate
	if constant := int64(p.ID.BitsPerSample()) * int64(p.SampleRate) * int64(p.Layout.Channels); constant > 0 {
		bitRate = constant
	}
	if bitRate <= 0 {
		return p.BlockAlign * int(max(1, min(4096/int64(p.BlockAlign), most)))
	}
	blocks := max(1, min(bitRate/8/pcmPacketsPerSecond/int64(p.BlockAlign), most))
	return p.BlockAlign << (bits.Len64(uint64(blocks)) - 1)
}

// ReadPacket reads the next packet. A short packet at the end of the file is not corrupt.
func (d *PCMDemuxer) ReadPacket(p *avcodec.Packet) error {
	size := d.PacketSize
	if size == 0 {
		if d.Stream.BlockAlign <= 0 {
			return fmt.Errorf("the size of a block of audio is not known: %w", avutil.ErrInvalidData)
		}
		size = PCMPacketSize(&d.Stream.Parameters) // The caller can change the codec at any time.
	}
	err := d.In.Reader.ReadPacket(p, size)
	p.Corrupt = false
	return err
}

// Seek implements [Seeker].
func (d *PCMDemuxer) Seek(_ *Stream, time int64, flags SeekFlags) error {
	s := d.In.Streams[0]
	block := int64(s.BlockAlign)
	if block == 0 {
		block = int64(s.ID.BitsPerSample() * s.Layout.Channels / 8)
	}
	byteRate := s.BitRate / 8
	if byteRate == 0 {
		byteRate = block * int64(s.SampleRate)
	}
	if block <= 0 || byteRate <= 0 || time > math.MaxInt64/byteRate {
		return errors.New("cannot calculate the position for the time")
	}
	rounding := avutil.RoundUp
	if flags&SeekBackward != 0 {
		rounding = avutil.RoundDown
	}
	num, den := int64(s.TimeBase.Num), int64(s.TimeBase.Den)
	blocks := avutil.Rescale(max(time, 0)*byteRate, num, den*block, rounding)
	if blocks > (math.MaxInt64-d.DataStart)/block {
		return errors.New("the time is too large")
	}
	d.In.SetNextTimes(s, avutil.Rescale(blocks*block, den, byteRate*num, avutil.RoundNearest))
	return d.In.Reader.SeekTo(d.DataStart + blocks*block)
}
