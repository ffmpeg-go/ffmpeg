// The demuxer for Musepack files of version 8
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

// Ported to Go from libavformat/mpc8.c in FFmpeg 9.1.

package musepack

import (
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/apetag"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const signature8 = "MPCK"

// demuxer8 reads files of version 8, which contain chunks.
type demuxer8 struct {
	in      *avformat.Input
	start   int64 // The position of the file header.
	samples int64
	tag     int64 // The position of the APE tag, or zero.
}

// readNumber reads a number with 7 bits in each byte.
//
// Parameters:
//   - next: returns the next byte.
//   - most: the largest number of bytes.
//
// The results are the number and the number of its bytes.
func readNumber(next func() byte, most int) (number uint64, size int) {
	for size < most {
		b := next()
		number = number<<7 | uint64(b&0x7F)
		size++
		if b&0x80 == 0 {
			break
		}
	}
	return number, size
}

// probe8 implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe8(start []byte) int {
	if len(start) < 16 || string(start[:4]) != signature8 {
		return 0
	}
	at := 4
	next := func() byte {
		at++
		if at <= len(start) {
			return start[at-1]
		}
		return 0
	}
	isLetter := func(b byte) bool { return b >= 'A' && b <= 'Z' }
	// As in FFmpeg, the limit is a few bytes after the end.
	for end := len(start) + 4; at < end+3; {
		first, second := next(), next()
		if !isLetter(first) || !isLetter(second) {
			return 0
		}
		number, digits := readNumber(next, 11)
		size := int64(number) - int64(digits)
		switch {
		case digits > 10 || size < 2:
			return 0
		case size >= int64(end-at+2):
			return avformat.ProbeScoreExtension - 1 // The file can be correct, but the header is not there yet.
		case first != 'S' || second != 'H':
			at += int(size) - 2
			continue
		}
		if checksum := next() | next() | next() | next(); size < 11 || size > 28 || checksum == 0 {
			return 0
		}
		return avformat.ProbeScoreMax
	}
	return 0
}

// readChunk reads the header of a chunk. The size is negative if it is not correct.
//
// Parameters:
//   - r: the reader.
func readChunk(r *avformat.Reader) (tag string, size int64) {
	start := r.Tell()
	tag = string(r.Next(2))
	number, _ := readNumber(r.Byte, math.MaxInt)
	header := r.Tell() - start
	if size = int64(number); size < math.MinInt64+header {
		return tag, -1
	}
	return tag, size - header // The size includes the header.
}

// open8 implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
func open8(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	d := &demuxer8{in: in, start: r.Tell()}
	if r.Tag() != signature8 {
		return nil, fmt.Errorf("not a Musepack8 file: %w", avutil.ErrInvalidData)
	}
	tag, size := "", int64(0)
	for tag != "SH" {
		if r.EOF() {
			return nil, fmt.Errorf("stream header not found: %w", avutil.ErrInvalidData)
		}
		position := r.Tell()
		if tag, size = readChunk(r); size < 0 {
			return nil, fmt.Errorf("invalid chunk length: %w", avutil.ErrInvalidData)
		}
		if tag != "SH" {
			if err := d.skipChunk(tag, position, size); err != nil {
				return nil, err
			}
		}
	}
	end := r.Tell() + size
	r.Skip(4) // The checksum.
	if version := r.Byte(); version != 8 {
		return nil, fmt.Errorf("stream version %d: %w", version, avutil.ErrUnsupported)
	}
	samples, _ := readNumber(r.Byte, math.MaxInt)
	readNumber(r.Byte, math.MaxInt) // The number of samples without sound at the start.
	d.samples = int64(samples)
	extradata, err := r.Bytes(2)
	if err != nil {
		return nil, err
	}
	rate := -1
	if code := int(extradata[0] >> 5); code < len(sampleRates) {
		rate = sampleRates[code]
	}
	s := in.AddStream(avcodec.Parameters{
		Type: avcodec.Audio, ID: "musepack8", Extradata: extradata, SampleRate: rate, BitsPerCodedSample: 16,
		Layout: avutil.ChannelLayout{Channels: int(extradata[1]>>4) + 1},
	}, avutil.Rational{Num: 1, Den: 90000})
	packetSamples := int64(frameSize) << (extradata[1] & 3 * 2)
	s.SetTimeBase(64, packetSamples, int64(rate))
	s.Start, s.Duration = 0, d.samples/packetSamples
	if left := end - r.Tell(); left > 0 {
		r.Skip(left)
	}
	d.tag = apetag.Read(in)
	return d, nil
}

// skipChunk goes to the end of a chunk that is not audio. If the chunk has the position of the index, it reads the index.
//
// Parameters:
//   - tag: the type of the chunk.
//   - position: the position of the chunk.
//   - size: the number of bytes after its header.
func (d *demuxer8) skipChunk(tag string, position, size int64) error {
	r := d.in.Reader
	if tag != "SO" {
		return r.Skip(size)
	}
	start := r.Tell()
	number, _ := readNumber(r.Byte, math.MaxInt)
	offset := int64(number)
	if start > math.MaxInt64-size || offset < 0 || offset > math.MaxInt64-position {
		return avutil.ErrInvalidData
	}
	if err := d.readIndex(position + offset); err != nil {
		return err
	}
	return r.SeekTo(start + size)
}

// readIndex reads the chunk with the index.
//
// Parameters:
//   - position: the position of the chunk.
func (d *demuxer8) readIndex(position int64) error {
	r := d.in.Reader
	invalid := func(text string) error {
		d.in.Warn(text)
		return fmt.Errorf("%s: %w", text, avutil.ErrInvalidData)
	}
	if len(d.in.Streams) == 0 {
		return invalid("No stream added before parsing seek table")
	}
	if r.SeekTo(position) != nil {
		return avutil.ErrInvalidData
	}
	tag, size := readChunk(r)
	if tag != "ST" || r.EOF() {
		return invalid("No seek table at given position")
	}
	if size > math.MaxInt32/10 || size <= 0 {
		return invalid("Bad seek table size")
	}
	data, err := r.Bytes(size)
	if err != nil {
		return invalid("seek table truncated")
	}

	bits := bitio.NewReader(data)
	next := func() byte { return byte(bits.Bits(8)) }
	number, _ := readNumber(next, 10)
	count := int64(number)
	if count > math.MaxUint32/4 || count > d.samples/frameSize {
		return invalid("Seek table is too big")
	}
	step := bits.Bits(4) // One entry is for 2^step packets.
	s := d.in.Streams[0]
	var last, beforeLast int64 // The two last positions.
	for i := range int64(2) {
		number, _ := readNumber(next, 10)
		at := int64(number) + d.start
		if int64(number) > math.MaxInt64-d.start {
			return avutil.ErrInvalidData
		}
		beforeLast, last = last, at
		s.AddEntry(avformat.IndexEntry{Position: at, Time: i, Key: true})
	}
	for i := int64(2); i < count; i++ {
		if bits.Left() < 13 {
			return avutil.ErrInvalidData
		}
		// The table contains the difference from a constant size.
		difference := int64(bits.Zeros(33))<<12 + int64(bits.Bits(12))
		if difference&1 != 0 {
			difference = -(difference &^ 1)
		}
		at := difference>>1 + 2*last - beforeLast
		beforeLast, last = last, at
		s.AddEntry(avformat.IndexEntry{Position: at, Time: i << step, Key: true})
	}
	return nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer8) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	for !r.EOF() {
		position := r.Tell()
		if d.tag != 0 && position >= d.tag {
			break
		}
		tag, size := readChunk(r)
		switch {
		case size < 0 || size > math.MaxInt32:
			return avutil.ErrInvalidData
		case tag == "AP":
			p.Duration = 1
			return r.ReadPacket(p, int(size))
		case tag == "SE":
			return io.EOF
		}
		d.skipChunk(tag, position, size) // A damaged index is not important.
	}
	return io.EOF
}

// Seek implements [avformat.Seeker].
func (d *demuxer8) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	i, err := d.in.SeekIndex(s, time, flags)
	if err == nil {
		d.in.SetNextTimes(s, s.Entries[i].Time)
	}
	return err
}
