// Formats that contain JPEG pictures
// Copyright (c) 2003 Alex Beregszaszi
// Copyright (c) 2002-2004 Michael Niedermayer
// Copyright (c) 2003 Alex Beregszaszi
// Copyright (c) 2011 Anatoly Nenashev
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

// Ported to Go from libavcodec/mjpegbdec.c, libavcodec/sp5xdec.c, libavcodec/mxpegdec.c and libavcodec/mjpegdec.c in FFmpeg 9.1.

package mjpeg

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// offsetDecoder decodes Motion JPEG B. A packet has a list with the positions of the segments, and it has no markers.
type offsetDecoder struct {
	*decoder
	isMedia100    bool
	width, height int // The size from the container, for Media 100.
}

// ReadPicture implements [picture.Reader].
func (o *offsetDecoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	data := packet.Data
	if o.isMedia100 {
		converted := avcodec.Packet{Data: data}
		if err := convertMedia100(&converted, o.width, o.height); err != nil {
			return nil, err
		}
		data = converted.Data
	}
	d := o.decoder
	d.isOpen, d.adobe, d.size = false, -1, len(data)
	for field := data; ; {
		next, err := d.readField(field)
		if err != nil {
			return nil, err
		}
		if d.endField() || next == 0 {
			break
		}
		field = data[min(next, len(data)):]
	}
	if !d.isOpen {
		return nil, nil // FFmpeg gives only a warning.
	}
	d.isOpen = false
	return d.frame.Take(), nil
}

// readField reads a picture or a field. The result is the position of the second field, or zero.
//
// Parameters:
//   - data: the field and the data after it.
func (d *decoder) readField(data []byte) (next int, err error) {
	d.restarts, d.skip = 0, 0
	head := bitio.NewBytes(data)
	head.Skip(4)
	if string(head.Next(4)) != "mjpg" {
		return 0, picture.Invalid("tag of the packet")
	}
	size := int(head.Big32())
	head.Skip(4) // The size with padding.
	// position reads a position. It is zero if the segment does not exist.
	position := func() int {
		if v := int(head.Big32()); v < len(data) {
			return v
		}
		return 0
	}
	next = position()
	if tables := position(); tables != 0 {
		d.segment = bitio.NewBytes(data[tables:])
		_ = d.readQuantizers() // As in FFmpeg, the decoder continues with the old table.
	}
	if tables := position(); tables != 0 {
		d.segment = bitio.NewBytes(data[tables:])
		_ = d.readHuffman()
	}
	if header := position(); header != 0 {
		d.segment = bitio.NewBytes(data[header:])
		d.lossless, d.isLS, d.progressive = false, false, false
		if err := d.readHeader(); err != nil {
			return 0, err
		}
	}
	scan, contents := position(), position()
	if scan != 0 {
		d.segment = bitio.NewBytes(data[scan:min(scan+size, len(data))])
		header := d.segment
		d.skip = contents - scan - int(header.Big16())
		_ = d.readScan() // The user gets the part of the picture before the error.
	}
	return next, nil
}

// shortDecoder decodes pictures that do not contain their headers.
type shortDecoder struct {
	*decoder
	isEscaped bool // The packet is a JPEG file without headers. If false, it has no zeros after bytes with the value 255.
	file      []byte
}

// shortHeader is the header of the pictures. The decoder writes the size into it.
const shortHeader = "\xFF\xC0\x00\x11\x08\x00\xF0\x01\x40\x03\x01\x22\x00\x02\x11\x01\x03\x11\x01"

// shortScan is the header of the scan.
const shortScan = "\xFF\xDA\x00\x0C\x03\x01\x00\x02\x11\x03\x11\x00\x3F\x00"

// shortQuantizers has the tables for luma and chroma, in the order of the file.
var shortQuantizers = [2][64]uint8{
	{
		13, 9, 10, 11, 10, 8, 13, 11, 10, 11, 14, 14, 13, 15, 19, 32,
		21, 19, 18, 18, 19, 39, 28, 30, 23, 32, 46, 41, 49, 48, 46, 41,
		45, 44, 51, 58, 74, 62, 51, 54, 70, 55, 44, 45, 64, 87, 65, 70,
		76, 78, 82, 83, 82, 50, 62, 90, 97, 90, 80, 96, 74, 81, 82, 79,
	},
	{
		14, 14, 14, 19, 17, 19, 38, 21, 21, 38, 79, 53, 45, 53, 79, 79,
		79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79,
		79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79,
		79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79,
	},
}

// ReadPicture implements [picture.Reader].
func (o *shortDecoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	if o.Stream.Width == 0 || o.Stream.Height == 0 {
		return nil, picture.Invalid("size of the picture")
	}
	file := append(o.file[:0], 0xFF, markerStart, 0xFF, markerQuantizer, 0, 132)
	for i, table := range shortQuantizers {
		file = append(append(file, byte(i)), table[:]...)
	}
	file = append(file, UsualTables...)
	start := len(file)
	file = append(file, shortHeader...)
	height, width := o.codedHeight, o.codedWidth
	if height == 0 {
		height, width = o.Stream.Height, o.Stream.Width
	}
	binary.BigEndian.PutUint16(file[start+5:], uint16(height))
	binary.BigEndian.PutUint16(file[start+7:], uint16(width))
	file = append(file, shortScan...)
	if o.isEscaped {
		const marker = 2 // The size of the first and of the last marker.
		if n := len(packet.Data); n > 2*marker {
			file = append(file, packet.Data[marker:n-marker]...)
		}
	} else {
		const head, room = 14, 1024 // Only so many bytes fit in the memory of FFmpeg.
		for _, v := range packet.Data[min(head, len(packet.Data)):] {
			if len(file) >= len(packet.Data)+room-3 {
				break
			}
			if file = append(file, v); v == 0xFF {
				file = append(file, 0)
			}
		}
	}
	o.file = append(file, 0xFF, markerEnd)
	return o.read(o.file)
}

// stackDecoder decodes pictures that contain many frames, one below the other.
type stackDecoder struct {
	*decoder
	stack    *avutil.Frame // The frames that the user does not have yet, or nil.
	next     int           // The number of the next frame.
	pts      int64
	duration int64
}

// newStackDecoder makes a [stackDecoder].
//
// Parameters:
//   - d: the decoder for the pictures.
func newStackDecoder(d *decoder) (picture.Reader, error) {
	if e := d.Stream.Extradata; len(e) >= 4 {
		d.stacked = int(int32(binary.LittleEndian.Uint32(e)))
	}
	if d.stacked <= 0 {
		return nil, picture.Invalid("number of frames in a picture")
	}
	return &stackDecoder{decoder: d}, nil
}

// ReadPicture implements [picture.Reader].
func (s *stackDecoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	s.Close()
	f, err := s.read(packet.Data)
	if err != nil {
		return nil, err
	}
	s.stack, s.next = f, 0
	s.pts, s.duration = packet.PTS, packet.Duration/int64(s.stacked)
	return s.NextPicture(), nil
}

// NextPicture implements [picture.Follower].
func (s *stackDecoder) NextPicture() *avutil.Frame {
	if s.stack == nil {
		return nil
	}
	height := s.Stream.Height
	f := s.stack.Share()
	f.Crop.Top = s.next * height
	f.Crop.Bottom = f.Height - (s.next+1)*height
	f.ApplyCrop(true)
	f.PTS, f.Duration = s.pts, s.duration
	if s.pts != avutil.NoTimestamp {
		s.pts += s.duration
	}
	if s.next++; s.next == s.stacked {
		s.Close()
	}
	return f
}

// Close implements [avcodec.Closer].
func (s *stackDecoder) Close() {
	if s.stack != nil {
		s.stack.Release()
		s.stack = nil
	}
}

// partialDecoder decodes MxPEG. A picture has only the parts that are different from the previous picture.
type partialDecoder struct {
	*decoder
	previous          *avutil.Frame
	hasHeader         bool   // There was a correct picture header.
	changed, complete []byte // One bit for each group: in the packet, and in all packets.
	isComplete        bool   // The packets contained all groups.
	groupsX, groupsY  int    // The size of the picture in the list of changes.
}

// Close implements [avcodec.Closer].
func (p *partialDecoder) Close() {
	p.decoder.Close()
	if p.previous != nil {
		p.previous.Release()
		p.previous = nil
	}
}

// ReadPicture implements [picture.Reader].
func (p *partialDecoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	d := p.decoder
	d.isPartial, d.isOpen = true, false
	p.changed = nil
	headers := 0
segments:
	for data := packet.Data; len(data) > 0; data = d.segment.Rest() {
		marker, start := findMarker(data)
		d.segment = bitio.NewBytes(data[start:])
		var err error
		switch marker {
		case 0, markerEnd:
			break segments
		case markerStart:
			if d.isOpen {
				break segments
			}
		case markerQuantizer:
			err = d.readQuantizers()
		case markerHuffman:
			err = d.readHuffman()
		case markerComment:
			err = p.readChanges()
		case markerFirstFrame:
			if headers++; headers > 1 {
				return nil, picture.Invalid("number of headers in the packet")
			}
			d.lossless, d.isLS, d.progressive = false, false, false
			if err = d.readHeader(); err == nil && d.isInterlaced {
				err = picture.Invalid("picture with two fields")
			}
			p.hasHeader = err == nil
		case markerScan:
			err = p.readScan()
		default:
			if marker >= markerJFIF && marker <= markerAPP15 {
				size := d.segment // The size includes itself.
				d.segment.Skip(int(size.Big16()))
			}
		}
		if err != nil {
			return nil, err
		}
	}
	if !d.isOpen {
		return nil, nil
	}
	if !p.isComplete {
		if p.changed != nil {
			p.keep(d.frame.Take())
			return nil, nil // The first frames have only some parts of the picture.
		}
		p.isComplete = true
	}
	f := d.frame.Take()
	p.keep(f.Share())
	return f, nil
}

// keep sets the previous picture.
//
// Parameters:
//   - f: the picture.
func (p *partialDecoder) keep(f *avutil.Frame) {
	if p.previous != nil {
		p.previous.Release()
	}
	p.previous = f
}

// readChanges reads a comment, which can contain the list of the groups that are different.
func (p *partialDecoder) readChanges() error {
	s := &p.segment
	head := *s
	size := int(head.Big16())
	data := s.Next(min(size, s.Left()))
	const headSize = 12
	if size <= 2+headSize || len(data) < size || string(data[2:5]) != "MXM" {
		return nil
	}
	data = data[2:]
	p.groupsX, p.groupsY = int(binary.LittleEndian.Uint16(data[4:])), int(binary.LittleEndian.Uint16(data[6:]))
	n := groups(p.groupsX*p.groupsY, 8)
	if n > len(data)-headSize {
		return picture.Invalid("size of the list of changes")
	}
	p.changed = data[headSize:][:n:n]
	if len(p.complete) != n {
		p.complete = make([]byte, n)
	}
	if p.isComplete {
		return nil
	}
	all := byte(math.MaxUint8)
	for i, v := range p.changed {
		p.complete[i] |= v
		all &= p.complete[i]
	}
	p.isComplete = all == math.MaxUint8
	return nil
}

// readScan reads a scan, and copies the groups that did not change.
func (p *partialDecoder) readScan() error {
	d := p.decoder
	if !p.hasHeader {
		return nil
	}
	if !d.isOpen {
		if !d.started || p.changed == nil {
			return nil
		}
		f, err := d.NewBlockFrame(d.codedWidth, d.codedHeight)
		if err != nil {
			return err
		}
		f.Key, f.Picture = false, avutil.PictureP
		d.setFrame(f)
		d.isOpen = true
	} else {
		d.frame.Key, d.frame.Picture = true, avutil.PictureI
	}
	d.changed, d.reference = p.changed, nil
	if p.changed != nil {
		if groups(d.width, 16) != p.groupsX || groups(d.height, 16) != p.groupsY {
			return nil
		}
		if last := p.previous; last == nil {
			f, err := d.NewBlockFrame(d.codedWidth, d.codedHeight)
			if err != nil {
				return err
			}
			p.previous = f
		} else if last.Width != d.frame.Width || last.Height != d.frame.Height || last.PixelFormat != d.frame.PixelFormat {
			return nil
		}
		d.reference = p.previous
	}
	_ = d.readScan() // The user gets the part of the picture before the error.
	return nil
}

// SensorReader decodes JPEG pictures that contain the values of a camera sensor, as in DNG files.
type SensorReader struct{ d *decoder }

// NewSensorReader makes a decoder.
func NewSensorReader() *SensorReader {
	d := newDecoder(&avcodec.Parameters{})
	d.isBayer = true
	return &SensorReader{d}
}

// Read decodes a picture. Its format is gray with 8 or 16 bits.
//
// Parameters:
//   - data: the picture.
func (r *SensorReader) Read(data []byte) (*avutil.Frame, error) { return r.d.read(data) }

// Close releases the memory of the decoder.
func (r *SensorReader) Close() { r.d.Close() }
