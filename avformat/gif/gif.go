// The demuxer and the muxer for GIF files
// Copyright (c) 2000 Fabrice Bellard, 2012 Vitaliy E Sugrobov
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

// Ported to Go from libavformat/gifdec.c and gif.c in FFmpeg 9.1.

// Package gif reads and writes GIF files.
package gif

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	codec = avcodec.ID("gif")

	signature87, signature89 = "GIF87a", "GIF89a"

	loopName = "NETSCAPE2.0" // The name of the extension with the number of repetitions.
)

// These are the types of the blocks in a file and of the extensions.
const (
	blockExtension = 0x21
	blockImage     = 0x2C
	blockEnd       = 0x3B

	extensionControl     = 0xF9 // The time and the transparent color of the next picture.
	extensionComment     = 0xFE
	extensionApplication = 0xFF
)

func init() {
	d := avformat.Descriptor{Name: "gif", LongName: "CompuServe Graphics Interchange Format (GIF)", Extensions: []string{"gif"}}
	muxer := avformat.MuxerDescriptor{
		Descriptor: d, VideoCodec: codec, OnlyUsualCodecs: true, OneStreamPerType: true, VariableRate: true, New: newMuxer,
	}
	muxer.Options = []string{"loop", "final_delay"}
	avformat.RegisterMuxer(&muxer)
	d.Options = []string{"min_delay", "max_gif_delay", "default_delay", "ignore_loop"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, GenericIndex: true, Probe: probe, Open: open})
}

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if len(start) < 10 || string(start[:6]) != signature87 && string(start[:6]) != signature89 {
		return 0
	}
	if start[6]|start[7] == 0 || start[8]|start[9] == 0 {
		return 0 // The width or the height is zero.
	}
	return avformat.ProbeScoreMax
}

// demuxer reads blocks of bytes. The parser divides them into pictures and finds their times.
type demuxer struct {
	*raw.Demuxer
	in *avformat.Input

	ignoreLoop bool
	plays      int // The number of repetitions in the file, or -1 for no limit.
	count      int // The number of complete repetitions.

	usualDelay int64
	pictures   int64
	duration   int64
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	const mostDelay = 100 * 60
	options.Int("min_delay", 2, 0, mostDelay) // As in FFmpeg, these two options have no effect.
	options.Int("max_gif_delay", math.MaxUint16, 0, math.MaxUint16)
	d := &demuxer{in: in, usualDelay: int64(options.Int("default_delay", 10, 0, mostDelay)), ignoreLoop: options.Bool("ignore_loop", true)}
	if err := options.Err(); err != nil {
		return nil, err
	}

	r := in.Reader
	if err := findSignature(r); err != nil {
		return nil, err
	}
	start := r.Tell() - int64(len(signature89))
	width, height, flags := int(r.Uint16(binary.LittleEndian)), int(r.Uint16(binary.LittleEndian)), r.Byte()
	r.Skip(1)
	aspect := int(r.Byte())
	if width == 0 || height == 0 {
		return nil, avutil.ErrInvalidData
	}
	s := in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: codec, Width: width, Height: height}, avutil.Rational{Num: 1, Den: 100})
	if aspect != 0 {
		s.SampleAspect = avutil.Rational{Num: aspect + 15, Den: 64}
	}
	if r.Seekable() {
		skipColors(r, flags)
		d.readBlocks()
	}
	if err := r.SeekTo(start); err != nil {
		return nil, err
	}

	s.Start, s.Duration, s.Frames = 0, d.duration, d.pictures
	if d.pictures > 1 {
		s.AverageRate, _ = avutil.Reduce(100, d.duration/d.pictures, math.MaxInt32)
	} else if d.duration != 0 {
		s.AverageRate = avutil.Rational{Num: 100, Den: int(d.duration)}
	}
	d.Demuxer = raw.New(in, s, options)
	return d, nil
}

// findSignature goes to the position after the signature of the file.
//
// Parameters:
//   - r: the reader.
func findSignature(r *avformat.Reader) error {
	for i := 0; i < len(signature89); i++ {
		b := r.Byte()
		if b != signature87[i] && b != signature89[i] {
			if i = -1; b == 'G' {
				i = 0
			}
		}
		if r.EOF() {
			return avutil.ErrInvalidData
		}
	}
	return nil
}

// skipColors ignores a list of colors.
//
// Parameters:
//   - r: the reader.
//   - flags: tells if the list is present, and its size.
func skipColors(r *avformat.Reader, flags byte) {
	if flags&0x80 != 0 {
		r.Skip(3 << (flags&7 + 1))
	}
}

// skipParts ignores the parts of a block.
//
// Parameters:
//   - r: the reader.
func skipParts(r *avformat.Reader) {
	for size := r.Byte(); size != 0; size = r.Byte() {
		if r.Skip(int64(size)) != nil {
			return
		}
	}
}

// readBlocks finds the number of pictures, the duration, the comment and the number of repetitions.
func (d *demuxer) readBlocks() {
	r := d.in.Reader
	for {
		kind := r.Byte()
		if kind == blockEnd || r.EOF() {
			return
		}
		switch kind {
		case blockExtension:
			if !d.readExtension() {
				return
			}
		case blockImage:
			r.Skip(8)
			skipColors(r, r.Byte())
			r.Skip(1)
			skipParts(r)
			d.pictures++
		default:
			return
		}
	}
}

// readExtension reads one extension. The result is false if the program must not read more blocks.
func (d *demuxer) readExtension() bool {
	r := d.in.Reader
	switch r.Byte() {
	case extensionComment:
		var comment []byte
		for size := r.Byte(); size != 0; size = r.Byte() {
			comment = append(comment, r.Next(int(size))...)
		}
		text, _, _ := bytes.Cut(comment, []byte{0})
		d.in.Metadata.Set("comment", string(text))
		return true
	case extensionControl:
		if size := r.Byte(); size != 4 {
			r.Skip(int64(size))
			break
		}
		r.Skip(1)
		delay := int64(r.Uint16(binary.LittleEndian))
		if delay == 0 {
			delay = d.usualDelay
		}
		d.duration += delay
		r.Skip(1)
	case extensionApplication:
		// part reads one part of the extension.
		part := func() []byte { return append([]byte(nil), r.Next(int(r.Byte()))...) }
		name := part()
		if len(name) == 0 {
			return false
		}
		if len(name) != len(loopName) {
			break
		}
		data := part()
		if len(data) == 0 {
			return false
		}
		if len(data) == 3 && data[0] == 1 {
			if d.plays = int(binary.LittleEndian.Uint16(data[1:])); d.plays == 0 {
				d.plays = -1
			}
		}
	}
	skipParts(r)
	return true
}

// ReadPacket implements [avformat.Demuxer]. It starts the file again if the file must be shown several times.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	if r := d.in.Reader; r.Seekable() && !d.ignoreLoop && r.EOF() {
		if d.count++; d.plays < 0 || d.count < d.plays {
			r.SeekTo(0)
		}
	}
	return d.Demuxer.ReadPacket(p)
}

// muxer writes a picture when it knows the time of the next one, because a picture contains its duration.
type muxer struct {
	avformat.RawMuxer
	plays      int // The number of repetitions, zero for no limit, or -1 for no extension.
	lastDelay  int64
	delay      int64
	previous   *avcodec.Packet
	isComplete bool // The last picture has the block for the end of the file.
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	out.Streams[0].SetTimeBase(64, 1, 100)
	return &muxer{
		RawMuxer: avformat.RawMuxer{Out: out}, plays: options.Int("loop", 0, -1, math.MaxUint16),
		lastDelay: int64(options.Int("final_delay", -1, -1, math.MaxUint16)),
	}, nil
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	if m.previous != nil {
		if err := m.writePrevious(p); err != nil {
			return err
		}
	}
	m.previous = p.Share()
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	if m.previous == nil {
		return errors.New("a GIF file must have a picture")
	}
	// As in FFmpeg, a last picture that is not correct is not an error.
	m.writePrevious(nil)
	if !m.isComplete {
		m.Out.Writer.Byte(blockEnd)
	}
	return nil
}

// writePrevious writes the previous picture.
//
// Parameters:
//   - next: the next picture, or nil after the last one.
func (m *muxer) writePrevious(next *avcodec.Packet) error {
	w, p := m.Out.Writer, m.previous
	data := p.Data
	if len(data) > 0 {
		m.isComplete = data[len(data)-1] == blockEnd
	}
	if w.Tell() == 0 {
		rest, err := m.writeHeader(data)
		if err != nil {
			return err
		}
		data = rest
	}
	defer p.Release()
	at := findDelay(data)
	if at <= 0 || at >= len(data)-2 {
		w.Write(data)
		return nil
	}
	switch {
	case next != nil && next.PTS != avutil.NoTimestamp:
		m.delay = min(max(next.PTS-p.PTS, 0), math.MaxUint16)
	case next == nil && m.lastDelay >= 0:
		m.delay = m.lastDelay
	case p.Duration != 0:
		m.delay = p.Duration
	}
	w.Write(data[:at])
	w.Uint16(uint16(m.delay))
	w.Write(data[at+2:])
	return nil
}

// writeHeader writes the header of the file, which is at the start of the first packet.
//
// Parameters:
//   - data: the packet.
//
// The result is the data after the header.
func (m *muxer) writeHeader(data []byte) ([]byte, error) {
	incorrect := errors.New("the packet is not a complete GIF picture")
	size := 13
	if len(data) < size {
		return nil, incorrect
	}
	if data[10]&0x80 != 0 {
		size += 3 << (data[10]&7 + 1)
	}
	if len(data) < size+2 {
		return nil, incorrect
	}
	w := m.Out.Writer
	w.Write(data[:size])
	if data[size] == blockExtension && data[size+1] == extensionApplication {
		size += 19 // The muxer replaces the number of repetitions.
	}
	if len(data) <= size {
		return nil, incorrect
	}
	if m.plays >= 0 {
		w.Write([]byte{blockExtension, extensionApplication, byte(len(loopName))})
		w.WriteString(loopName)
		w.Write([]byte{3, 1})
		w.Uint16(uint16(m.plays))
		w.Byte(0)
	}
	return data[size:], nil
}

// findDelay returns the position of the duration in a picture, or zero if the picture does not contain it.
//
// Parameters:
//   - data: the picture.
func findDelay(data []byte) int {
	at := 0
	next := func() byte {
		if at < len(data) {
			at++
			return data[at-1]
		}
		return 0
	}
	for at < len(data) {
		if next() != blockExtension {
			return 0
		}
		kind := next()
		if kind == extensionControl {
			return at + 2
		}
		for at < len(data) {
			size := int(next())
			if size == 0 {
				break
			}
			at = min(at+size, len(data))
		}
	}
	return 0
}
