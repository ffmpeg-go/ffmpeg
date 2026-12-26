// The demuxer for APNG files
// Copyright (c) 2014 Benoit Fouet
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

// Ported to Go from libavformat/apngdec.c in FFmpeg 9.1.

// Package apng reads and writes APNG files, which are PNG files with an animation.
package apng

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var big = binary.BigEndian

const (
	codec     = avcodec.ID("apng")
	signature = "\x89PNG\r\n\x1a\n"

	// These are the names of the chunks.
	chunkHeader    = "IHDR"
	chunkAnimation = "acTL"
	chunkFrame     = "fcTL"
	chunkData      = "IDAT"
	chunkMoreData  = "fdAT"
	chunkEnd       = "IEND"

	chunkSize       = 12 // The bytes of a chunk without its contents: the size, the name and the checksum.
	headerSize      = 13
	animationSize   = 8
	frameSize       = 26
	largestContents = math.MaxInt32
)

// These are the operations between two frames.
const (
	disposeBackground = 1
	disposePrevious   = 2
	blendSource       = 0
)

func init() {
	d := avformat.Descriptor{Name: "apng", LongName: "Animated Portable Network Graphics"}
	muxer := avformat.MuxerDescriptor{
		Descriptor: d, VideoCodec: codec, OnlyUsualCodecs: true, OneStreamPerType: true, VariableRate: true, New: newMuxer,
	}
	muxer.Extensions, muxer.Options = []string{"apng"}, []string{"plays", "final_delay"}
	avformat.RegisterMuxer(&muxer)
	d.Options = []string{"ignore_loop", "max_fps", "default_fps"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, GenericIndex: true, Probe: probe, Open: open})
}

// probe implements the function Probe of the descriptor. The file must have the header, the description of the animation and
// the data in this order.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if len(start) < len(signature) || string(start[:len(signature)]) != signature {
		return 0
	}
	hasHeader, isAnimation := false, false
	for rest := start[len(signature):]; len(rest) >= 8; {
		size, name := int64(big.Uint32(rest)), string(rest[4:8])
		contents := rest[8:]
		if size > largestContents || name != chunkData && size+4 > int64(len(contents)) {
			return 0
		}
		switch name {
		case chunkHeader:
			if size != headerSize || hasHeader ||
				avutil.CheckImageSize(int(int32(big.Uint32(contents))), int(int32(big.Uint32(contents[4:])))) != nil {
				return 0
			}
			hasHeader = true
		case chunkAnimation:
			if !hasHeader || isAnimation || size != animationSize || big.Uint32(contents) == 0 {
				return 0
			}
			isAnimation = true
		case chunkData:
			if isAnimation {
				return avformat.ProbeScoreMax
			}
			return 0
		}
		rest = contents[size+4:]
	}
	return 0
}

// demuxer reads one frame of the animation in each packet.
type demuxer struct {
	in         *avformat.Input
	stream     *avformat.Stream
	ignoreLoop bool
	mostRate   int // The largest frame rate, or zero for no limit.
	usualRate  int
	plays      uint32 // The number of repetitions, or zero for no limit.
	played     uint32
	sequence   uint32 // The correct number of the next chunk.
	moved      bool   // The program changed the position. Then the next number can have any value.
	duration   int64
	isKey      bool
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{
		in: in, ignoreLoop: options.Bool("ignore_loop", true), mostRate: options.Int("max_fps", 0, 0, math.MaxInt32),
		usualRate: options.Int("default_fps", 15, 0, math.MaxInt32),
	}
	if err := options.Err(); err != nil {
		return nil, err
	}
	r := in.Reader
	header, err := r.Bytes(int64(len(signature)) + chunkSize + headerSize)
	if err != nil || string(header[:len(signature)]) != signature {
		return nil, avutil.ErrInvalidData
	}
	// The first packet starts at the first chunk of a frame. The extradata contains all chunks before it.
	extradata := header[len(signature):]
	if big.Uint32(extradata) != headerSize || string(extradata[4:8]) != chunkHeader {
		return nil, avutil.ErrInvalidData
	}
	width, height := int(int32(big.Uint32(extradata[8:]))), int(int32(big.Uint32(extradata[12:])))
	if err := avutil.CheckImageSize(width, height); err != nil {
		return nil, err
	}
	for isAnimation := false; ; {
		next := r.Peek(8)
		if len(next) < 8 {
			return nil, avutil.ErrInvalidData
		}
		size, name := int64(big.Uint32(next)), string(next[4:])
		if size > largestContents-chunkSize {
			return nil, avutil.ErrInvalidData
		}
		if name == chunkFrame {
			if !isAnimation || size != frameSize {
				return nil, avutil.ErrInvalidData
			}
			break
		}
		chunk, err := r.Bytes(size + chunkSize)
		if err != nil {
			return nil, err
		}
		if name == chunkAnimation {
			if size < animationSize {
				return nil, avutil.ErrInvalidData
			}
			isAnimation = true
			if d.plays = big.Uint32(chunk[12:]); d.plays != 1 && r.Size() < 0 {
				in.Warn("Could not ensure seekback, will not loop")
				d.plays = 1
			}
		}
		extradata = append(extradata, chunk...)
	}
	d.stream = in.AddStream(avcodec.Parameters{
		Type: avcodec.Video, ID: codec, Width: width, Height: height, Extradata: extradata,
	}, avutil.Rational{Num: 1, Den: 100_000})
	return d, nil
}

// checkSequence reports a chunk that is not at its correct position.
//
// Parameters:
//   - name: the name of the chunk.
//   - number: the number in the chunk.
func (d *demuxer) checkSequence(name string, number uint32) {
	if d.moved {
		d.sequence, d.moved = number, false
	}
	if number != d.sequence {
		d.in.Warn(fmt.Sprintf("Invalid %s sequence number %d, expected %d", name, number, d.sequence))
	}
	d.sequence = number + 1
}

// Repositioned implements [avformat.Repositioner].
func (d *demuxer) Repositioned() { d.moved = true }

// readFrameHeader reads the chunk that describes a frame.
//
// Parameters:
//   - contents: the contents of the chunk.
func (d *demuxer) readFrameHeader(contents []byte) error {
	at := func(i int) uint32 { return big.Uint32(contents[i:]) }
	number, width, height, x, y := at(0), at(4), at(8), at(12), at(16)
	delay := avutil.Rational{Num: int(big.Uint16(contents[20:])), Den: int(big.Uint16(contents[22:]))}
	dispose, blend := contents[24], contents[25]
	d.checkSequence(chunkFrame, number)

	if delay.Den == 0 {
		delay.Den = 100
	}
	if delay.Num == 0 || d.mostRate != 0 && delay.Den/delay.Num > d.mostRate {
		delay = avutil.Rational{Num: 1, Den: int(uint16(d.usualRate))}
	}
	d.duration = 0
	if delay.Den != 0 {
		d.duration = avutil.RescaleTime(int64(delay.Num), avutil.Rational{Num: 1, Den: delay.Den}, d.stream.TimeBase)
	}

	fullWidth, fullHeight := uint32(d.stream.Width), uint32(d.stream.Height)
	if width == fullWidth && height == fullHeight && x == 0 && y == 0 {
		if number == 0 && dispose == disposePrevious {
			dispose = disposeBackground
		}
		d.isKey = dispose == disposeBackground || blend == blendSource
		return nil
	}
	if number == 0 || x >= fullWidth || width > fullWidth-x || y >= fullHeight || height > fullHeight-y {
		return avutil.ErrInvalidData
	}
	d.isKey = false
	return nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	const frameChunk = chunkSize + frameSize
	r.Peek(frameChunk + 8) // The program goes back to the start of these bytes.
	size, name := r.Big32(), r.Tag()
	if r.EOF() {
		return io.EOF
	}
	switch name {
	case chunkFrame:
		if size != frameSize {
			return avutil.ErrInvalidData
		}
		return d.readFrame(p)
	case chunkEnd:
		if d.played++; d.ignoreLoop || d.plays >= 1 && d.played == d.plays {
			r.Skip(-8)
			return io.EOF
		}
		d.sequence = 0
		return r.SeekTo(int64(len(d.stream.Extradata) + len(signature)))
	}
	r.Skip(int64(size) + 4)
	return fmt.Errorf("the chunk %q between the frames: %w", name, avutil.ErrUnsupported)
}

// readFrame reads one frame.
//
// Parameters:
//   - p: gets all chunks of the frame.
func (d *demuxer) readFrame(p *avcodec.Packet) error {
	r := d.in.Reader
	contents := append([]byte(nil), r.Next(frameSize+4)...)
	if len(contents) < frameSize+4 {
		contents = append(contents, make([]byte, frameSize)...)
	}
	if err := d.readFrameHeader(contents); err != nil {
		return err
	}
	size, name := int64(r.Big32()), r.Tag()
	const before = chunkSize + frameSize + 8
	if size > largestContents-before-4 || name == chunkFrame || name == chunkEnd {
		return avutil.ErrInvalidData // The frame has no data.
	}
	if err := r.Skip(-before); err != nil {
		return err
	}
	p.Position = r.Tell()
	for total := before + size + 4; ; total = size + chunkSize {
		start := len(p.Data)
		if err := r.AppendPacket(p, int(total)); err != nil {
			return err
		}
		if name == chunkMoreData {
			if size < 4 || int64(len(p.Data)-start) != total {
				return avutil.ErrInvalidData
			}
			d.checkSequence(chunkMoreData, big.Uint32(p.Data[int64(len(p.Data))-size-4:]))
		}
		r.Peek(8)
		size, name = int64(r.Big32()), r.Tag()
		isLast := name == "" || name == "\x00\x00\x00\x00" || name == chunkFrame || name == chunkEnd
		if !isLast && size > largestContents-chunkSize {
			return avutil.ErrInvalidData
		}
		if err := r.Skip(-8); err != nil {
			return err
		}
		if isLast {
			break
		}
	}
	p.Key, p.Duration = d.isKey, d.duration
	return nil
}
