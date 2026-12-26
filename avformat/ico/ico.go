// The demuxer and the muxer for Windows icons
// Copyright (c) 2011 Peter Ross, 2012 Michael Bradshaw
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

// Ported to Go from libavformat/icodec.c and icoenc.c in FFmpeg 9.1.

// Package ico reads and writes the icon files of Microsoft Windows. A file contains one icon with several sizes.
package ico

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
	codecBMP = avcodec.ID("bmp")
	codecPNG = avcodec.ID("png")

	signaturePNG = "\x89PNG\r\n\x1a\n"

	directorySize = 6  // The size of the header of the file.
	entrySize     = 16 // The size of the description of a picture.
	fileHeader    = 14 // The size of the header of a BMP file. An icon does not have it.
	infoSize      = 40 // The size of the second header of a BMP file.
)

func init() {
	d := avformat.Descriptor{Name: "ico", LongName: "Microsoft Windows ICO"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, NoTimestamps: true, Probe: probe, Open: open})
	d.Extensions = []string{"ico"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{Descriptor: d, VideoCodec: codecBMP, NoTimestamps: true, New: newMuxer})
}

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	const largest = avformat.ProbeScoreMax
	if len(start) < directorySize+entrySize || little.Uint32(start) != 1<<16 {
		return 0
	}
	count, checked := int(little.Uint16(start[4:])), 0
	if count == 0 {
		return 0
	}
	for i := range count {
		if directorySize+(i+1)*entrySize > len(start) {
			break
		}
		entry := start[directorySize+i*entrySize:]
		offset := int64(little.Uint32(entry[12:]))
		if little.Uint16(entry[4:])&^1 != 0 || entry[7] != 0 || little.Uint32(entry[8:]) < infoSize || offset < directorySize+entrySize {
			return min(i, largest/4)
		}
		if offset > int64(len(start)-8) {
			continue
		}
		if start[offset] != infoSize && string(start[offset:offset+8]) != signaturePNG {
			return min(i, largest/4)
		}
		checked++
	}
	if checked < count {
		return largest/4 + min(checked, 1)
	}
	return largest/2 + 1
}

// picture is one size of the icon.
type picture struct {
	offset int64
	size   int
	colors uint32 // The number of colors, or zero.
}

// demuxer gives each picture its own stream with one packet.
type demuxer struct {
	in       *avformat.Input
	pictures []picture
	next     int
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	r.Skip(4)
	d := &demuxer{in: in, pictures: make([]picture, r.Uint16(little))}
	if len(d.pictures) == 0 {
		return nil, avutil.ErrInvalidData
	}
	for i := range d.pictures {
		if r.SeekTo(directorySize+int64(i)*entrySize) != nil {
			return nil, avutil.ErrInvalidData
		}
		par := avcodec.Parameters{Type: avcodec.Video, Width: int(r.Byte()), Height: int(r.Byte())}
		p := &d.pictures[i]
		if p.colors = uint32(r.Byte()); p.colors == 255 {
			p.colors = 0
		}
		r.Skip(5)
		if p.size = int(int32(r.Uint32(little))); p.size <= 0 || p.size > math.MaxInt32-fileHeader {
			return nil, fmt.Errorf("invalid image size %d: %w", p.size, avutil.ErrInvalidData)
		}
		if p.offset = int64(int32(r.Uint32(little))); p.offset < 0 || r.SeekTo(p.offset) != nil {
			return nil, avutil.ErrInvalidData
		}
		switch kind := r.Uint32(little); {
		case kind == infoSize && p.size >= infoSize:
			par.ID = codecBMP
			if width := int(int32(r.Uint32(little))); width != 0 {
				par.Width = width
			}
			if height := int(int32(r.Uint32(little))); height != 0 {
				par.Height = height / 2 // The second half is the mask.
			}
		case kind == little.Uint32([]byte(signaturePNG)):
			par.ID, par.Width, par.Height = codecPNG, 0, 0
		default:
			return nil, avutil.ErrInvalidData
		}
		in.AddStream(par, avutil.Rational{Num: 1, Den: 90000})
	}
	return d, nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	if d.next >= len(d.pictures) {
		return io.EOF
	}
	r, picture := d.in.Reader, &d.pictures[d.next]
	if err := r.SeekTo(picture.offset); err != nil {
		return err
	}
	if d.in.Streams[d.next].ID == codecPNG {
		if err := r.ReadPacket(p, picture.size); err != nil {
			return err
		}
	} else if err := d.readBMP(p, picture); err != nil {
		return err
	}
	p.Stream, p.Key = d.next, true
	d.next++
	return nil
}

// readBMP reads a picture and makes a BMP file from it.
//
// Parameters:
//   - p: gets the file.
//   - picture: the picture.
func (d *demuxer) readBMP(p *avcodec.Packet, picture *picture) error {
	header := append([]byte("BM"), make([]byte, fileHeader-2)...)
	little.PutUint32(header[2:], uint32(fileHeader+picture.size))
	p.SetBuffer(nil, header)
	if err := d.in.Reader.AppendPacket(p, picture.size); err != nil {
		return err
	}
	p.Position = -1
	if len(p.Data) != fileHeader+picture.size {
		return avutil.ErrInvalidData
	}
	info := p.Data[fileHeader:]
	depth := int(little.Uint16(info[14:]))
	d.in.Streams[0].BitsPerCodedSample = depth
	if colors := little.Uint32(info[32:]); colors != 0 {
		picture.colors = colors
	}
	if depth <= 8 && picture.colors == 0 {
		picture.colors = 1 << depth
		little.PutUint32(info[32:], picture.colors)
	}
	if picture.colors > math.MaxInt32/4-fileHeader-infoSize {
		return avutil.ErrInvalidData
	}
	little.PutUint32(p.Data[10:], fileHeader+infoSize+picture.colors*4)
	little.PutUint32(info[8:], uint32(int32(little.Uint32(info[8:]))/2))
	return nil
}

// entry describes a picture that the muxer wrote.
type entry struct {
	offset, size  int64
	width, height int
	depth         int
}

// muxer writes the pictures, and then their descriptions at the start of the file.
type muxer struct {
	avformat.RawMuxer
	entries []entry
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	return &muxer{RawMuxer: avformat.RawMuxer{Out: out}}, nil
}

// checkStream returns an error if the format does not permit a stream.
//
// Parameters:
//   - s: the stream.
func checkStream(s *avformat.Stream) error {
	switch f := s.PixelFormat; s.ID {
	case codecBMP:
		if f != avutil.PixelFormatPAL8 && f != avutil.PixelFormatRGB555LE && f != avutil.PixelFormatBGR24 && f != avutil.PixelFormatBGRA {
			return errors.New("BMP must be 1bit, 4bit, 8bit, 16bit, 24bit, or 32bit")
		}
	case codecPNG:
		if f != avutil.PixelFormatRGBA {
			return errors.New("PNG in ico requires pixel format to be rgba")
		}
	default:
		return fmt.Errorf("Unsupported codec %s", s.ID)
	}
	if s.Width > 256 || s.Height > 256 {
		return fmt.Errorf("Unsupported dimensions %dx%d (dimensions cannot exceed 256x256)", s.Width, s.Height)
	}
	return nil
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	w := m.Out.Writer
	if !w.Seekable() {
		return errors.New("Output is not seekable")
	}
	for _, s := range m.Out.Streams {
		if err := checkStream(s); err != nil {
			return err
		}
	}
	w.Uint16(0)
	w.Uint16(1) // The file is an icon, not a cursor.
	w.Zeros(2 + entrySize*len(m.Out.Streams))
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	if len(m.entries) >= len(m.Out.Streams) {
		return fmt.Errorf("ICO already contains %d images: %w", len(m.entries), avutil.ErrInvalidData)
	}
	w, s := m.Out.Writer, m.Out.Streams[p.Stream]
	e := entry{offset: w.Tell(), width: s.Width, height: s.Height}
	if s.ID == codecPNG {
		e.depth, e.size = s.BitsPerCodedSample, int64(len(p.Data))
		w.Write(p.Data)
	} else {
		if len(p.Data) < fileHeader+infoSize || little.Uint32(p.Data[fileHeader:]) != infoSize {
			return errors.New("Invalid BMP")
		}
		mask := s.Height * (s.Width + 7) / 8
		e.depth, e.size = int(int16(little.Uint16(p.Data[28:]))), int64(len(p.Data)-fileHeader+mask)
		w.Write(p.Data[fileHeader:22])
		w.Uint32(little.Uint32(p.Data[22:]) * 2)
		w.Write(p.Data[26:])
		w.Zeros(mask) // All pixels are visible.
	}
	m.entries = append(m.entries, e)
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	w := m.Out.Writer
	w.SeekTo(4)
	w.Uint16(uint16(len(m.entries)))
	for i, s := range m.Out.Streams {
		var e entry
		if i < len(m.entries) {
			e = m.entries[i]
		}
		w.Byte(byte(e.width)) // 256 is written as zero.
		w.Byte(byte(e.height))
		colors := byte(0)
		if s.ID == codecBMP && s.PixelFormat == avutil.PixelFormatPAL8 && e.depth < 8 {
			colors = 1 << e.depth
		}
		w.Byte(colors)
		w.Byte(0)
		w.Uint16(1)
		w.Uint16(uint16(e.depth))
		w.Uint32(uint32(e.size))
		w.Uint32(uint32(e.offset))
	}
	return nil
}
