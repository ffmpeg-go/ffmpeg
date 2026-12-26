// The common parts of the demuxers for text screens
// Copyright (c) 2010 Peter Ross <pross@xvid.org>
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

// Ported to Go from libavformat/bintext.c in FFmpeg 9.1.

// Package textscreen reads files with the contents of a text screen: the characters and their colors. Artists and electronic
// bulletin boards made such files in the time of MS-DOS.
package textscreen

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var little = binary.LittleEndian

const (
	columns    = 80 // The usual number of characters in a line.
	fontWidth  = 8
	fontHeight = 16 // The usual height of a character.
	cell       = 2  // The number of bytes for a character and its color.
)

// screen is the common part of the demuxers.
type screen struct {
	*avformat.Reader
	in     *avformat.Input
	stream *avformat.Stream

	width, height int   // The size of the picture from the options, or zero.
	part          int   // The number of bytes that a simulated terminal receives for each frame.
	size          int64 // The number of bytes before the metadata at the end of the file.
}

// newScreen adds the video stream, and reads the options.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
//   - speed: the name of the option for the speed of the terminal.
//   - id: the codec.
func newScreen(in *avformat.Input, options *avutil.Options, speed string, id avcodec.ID) *screen {
	type size struct{ width, height int }
	d := &screen{Reader: in.Reader, in: in}
	picture := avutil.Option(options, "video_size", size{}, func(s string) (v size, err error) {
		v.width, v.height, err = avutil.ParseImageSize(s)
		return v, err
	})
	d.width, d.height = picture.width, picture.height
	rate := avutil.Option(options, "framerate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate)
	d.stream = in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: id}, avutil.Rational{Num: 1, Den: 90000})
	d.stream.SetTimeBase(60, int64(rate.Den), int64(rate.Num))
	bytes := float64(options.Int(speed, 6000, 1, math.MaxInt32))
	d.part = int(min(max(d.stream.TimeBase.Float()*bytes, 1), math.MaxInt32))
	return d
}

// setHeight calculates the height of the picture from the number of characters.
func (d *screen) setHeight() {
	line := int64(d.stream.Width / fontWidth * cell)
	d.stream.Height = int(int32(d.size / line * fontHeight))
}

// text reads a field of the metadata. The text can end with a zero. The result ok is false if the field is not complete.
//
// Parameters:
//   - size: the number of bytes in the field.
//   - used: the largest number of characters.
func (d *screen) text(size, used int) (text string, ok bool) {
	data, err := d.Bytes(int64(size))
	if err != nil {
		return "", false
	}
	for i, c := range data[:used] {
		if c == 0 {
			return string(data[:i]), true
		}
	}
	return string(data[:used]), true
}

// readFields reads the fields of the metadata of the program EFI. Each one starts with the number of its characters.
//
// Parameters:
//   - acceptEmpty: true to keep fields without text.
//   - fields: the names and the sizes of the fields.
//
// The result is false if a number is not correct.
func (d *screen) readFields(acceptEmpty bool, fields ...field) bool {
	for _, f := range fields {
		used := int(d.Byte())
		if used < 1 || used > f.size {
			return false
		}
		if text, ok := d.text(f.size, used); ok && (acceptEmpty || text != "") {
			d.in.Metadata.Set(f.name, text)
		}
	}
	return true
}

// field is a text in the metadata.
type field struct {
	name string
	size int
}

// readSauce reads the metadata record at the end of the file (Standard Architecture for Universal Comment Extensions). The
// function decreases the size of the screen by the size of the record.
//
// Parameters:
//   - setWidth: true to use the width in the record for the picture.
//
// The result found tells if there is a record. The result wide tells if the record gives the width.
func (d *screen) readSauce(setWidth bool) (found, wide bool) {
	const (
		recordSize   = 128
		commentSize  = 64
		commentMark  = "COMNT"
		characters   = 1 // The types of data.
		binaryText   = 5
		extendedText = 6
	)
	start := d.Size() - recordSize
	if start < 0 {
		return false, false
	}
	d.SeekTo(start)
	if mark := d.Tag(); mark != "SAUC" {
		d.Skip(3)
		return false, false
	}
	if rest := string(d.Next(3)); rest != "E00" {
		return false, false
	}
	set := func(fields ...field) {
		for _, f := range fields {
			if text, ok := d.text(f.size, f.size); ok && text != "" {
				d.in.Metadata.Set(f.name, text)
			}
		}
	}
	set(field{"title", 35}, field{"artist", 20}, field{"publisher", 20}, field{"date", 8})
	d.Skip(4)
	data, file := d.Byte(), d.Byte()
	first := int(d.Uint16(little))
	d.Skip(2)
	comments := int64(d.Byte())
	d.Skip(5)
	set(field{"encoder", 22})
	if setWidth && data != 0 && file != 0 {
		width := 0
		switch {
		case data == characters && file <= 2, data == binaryText && file == math.MaxUint8, data == extendedText:
			width = first * fontWidth
		case data == binaryText && file == 1:
			width, wide = first*2*fontWidth, true
		case data == binaryText:
			width, wide = int(file)*2*fontWidth, true
		}
		if wide = wide || width != 0; wide {
			d.stream.Width = width
		}
	}
	d.size -= recordSize
	if comments == 0 {
		return true, wide
	}
	d.SeekTo(start - commentSize*comments - int64(len(commentMark)))
	if mark, err := d.Bytes(int64(len(commentMark))); err != nil || string(mark) != commentMark {
		return true, wide
	}
	d.size -= commentSize*comments + int64(len(commentMark))
	var text []byte
	for range comments {
		line, err := d.Bytes(commentSize)
		if err != nil {
			break
		}
		text = append(append(text, line...), '\n')
	}
	for i, c := range text {
		if c == 0 {
			text = text[:i]
			break
		}
	}
	d.in.Metadata.Set("comment", string(text))
	return true, wide
}

// ReadPacket implements [avformat.Demuxer]. If the size of the screen is known, all data is in one packet.
func (d *screen) ReadPacket(p *avcodec.Packet) error {
	size := int64(d.part)
	switch {
	case d.size != 0:
		size, d.size = d.size, -1
	case d.EOF():
		size = -1
	}
	if size < 0 || size > math.MaxInt32 || d.Reader.ReadPacket(p, int(size)) != nil {
		return fmt.Errorf("there is no more data: %w", avutil.ErrInvalidData)
	}
	p.Key = true
	return nil
}
