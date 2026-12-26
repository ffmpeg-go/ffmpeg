// Decoder for the image subtitles of Blu-ray
// Copyright (c) 2009 Stephen Backway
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

// Ported to Go from libavcodec/pgssubdec.c in FFmpeg 9.1.

package bitmapsub

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	registerDecoder("pgssub", "HDMV Presentation Graphic Stream subtitles", "hdmv_pgs_subtitle",
		func(f format, options *avutil.Options) (packetReader, error) {
			return &blurayDecoder{format: f, forcedOnly: options.Bool(forcedOnly, false), presentationStart: avutil.NoTimestamp}, nil
		}, forcedOnly)
}

// These are the types of the segments of a packet.
const (
	bluraySegmentPalette      = 0x14
	bluraySegmentObject       = 0x15
	bluraySegmentPresentation = 0x16
	bluraySegmentDisplay      = 0x80
)

// These are the largest numbers of items that the decoder keeps.
const (
	mostBlurayPalettes   = 8
	mostBlurayObjects    = 64
	mostBlurayPlacements = 2
)

// blurayObject is an image.
type blurayObject struct {
	width, height int
	runs          []byte
	missing       int // The number of bytes that come in the next segments.
}

// blurayPlacement puts an object on the screen.
type blurayPlacement struct {
	object   uint16
	x, y     int
	isForced bool
}

// blurayPalette contains the colors of a subtitle.
type blurayPalette struct {
	id     byte
	colors [256]uint32
}

// blurayDecoder is the decoder for the Presentation Graphic Stream.
type blurayDecoder struct {
	format
	forcedOnly bool
	palettes   []blurayPalette
	objects    map[uint16]*blurayObject

	presentationStart int64 // The time of the presentation in microseconds, or avutil.NoTimestamp.
	palette           byte
	placements        []blurayPlacement
}

// read implements [packetReader]. As in C, the decoder ignores a segment that is not correct.
func (d *blurayDecoder) read(p *avcodec.Packet, start int64) (subtitle *avutil.Frame, err error) {
	const headerSize = 3
	if len(p.Data) < headerSize {
		return nil, invalid("a packet with %d bytes", len(p.Data))
	}
	data := withPadding(p.Data)
	for position := 0; position < len(p.Data); {
		kind, size := data[position], int(binary.BigEndian.Uint16(data[position+1:]))
		position += headerSize
		if kind != bluraySegmentDisplay && size > len(p.Data)-position {
			break
		}
		switch segment := data[min(position, len(p.Data)):]; kind {
		case bluraySegmentPalette:
			d.readPalette(segment, size)
		case bluraySegmentObject:
			d.readObject(segment, size)
		case bluraySegmentPresentation:
			d.presentationStart = start
			d.readPresentation(segment, size)
		case bluraySegmentDisplay:
			if subtitle != nil {
				break // There is one subtitle in a packet.
			}
			if d.presentationStart != avutil.NoTimestamp {
				start = d.presentationStart
			}
			d.presentationStart = avutil.NoTimestamp
			subtitle = d.show(start)
		}
		position += size
	}
	return subtitle, nil
}

// paddingSize is the number of zero bytes after a packet in C. The decoders read some fields although a segment is too short.
const paddingSize = 64

// withPadding returns a copy of a packet with zero bytes at its end.
//
// Parameters:
//   - data: the packet.
func withPadding(data []byte) []byte {
	padded := make([]byte, len(data)+paddingSize)
	copy(padded, data)
	return padded
}

// findPalette returns a palette, or nil.
//
// Parameters:
//   - id: the number of the palette in the stream.
func (d *blurayDecoder) findPalette(id byte) *blurayPalette {
	for i := range d.palettes {
		if d.palettes[i].id == id {
			return &d.palettes[i]
		}
	}
	return nil
}

// readPalette changes the colors of a palette.
//
// Parameters:
//   - data: the data from the start of the segment to the end of the packet.
//   - size: the size of the segment.
func (d *blurayDecoder) readPalette(data []byte, size int) {
	const headerSize, entrySize = 2, 5
	palette := d.findPalette(data[0])
	if palette == nil {
		count := len(d.palettes)
		if count >= mostBlurayPalettes {
			return
		}
		if d.palettes == nil {
			d.palettes = make([]blurayPalette, 0, mostBlurayPalettes)
		}
		// As in C, a new palette starts with the colors of an earlier palette at this position. Some streams do not define all colors.
		d.palettes = d.palettes[:count+1]
		palette = &d.palettes[count]
		palette.id = data[0]
	}
	m := &highMatrix
	if d.stream.Height > 0 && d.stream.Height <= 576 {
		m = &standardMatrix
	}
	for i := headerSize; i < size; i += entrySize {
		entry := data[i:][:entrySize]
		palette.colors[entry[0]] = uint32(entry[4])<<24 | m.toRGB(entry[1], entry[3], entry[2])
	}
}

// readObject reads an image or a part of an image.
//
// Parameters:
//   - data, size: refer to [blurayDecoder.readPalette].
func (d *blurayDecoder) readObject(data []byte, size int) {
	const headerSize, imageHeaderSize, isFirst = 4, 7, 0x80
	if size <= headerSize {
		return
	}
	id := binary.BigEndian.Uint16(data)
	object := d.objects[id]
	if object == nil {
		if len(d.objects) >= mostBlurayObjects {
			return
		}
		if d.objects == nil {
			d.objects = map[uint16]*blurayObject{}
		}
		object = new(blurayObject)
		d.objects[id] = object
	}
	body := data[headerSize:size]
	if data[3]&isFirst == 0 {
		if len(body) <= object.missing {
			object.runs = append(object.runs, body...)
			object.missing -= len(body)
		}
		return
	}
	if len(body) <= imageHeaderSize {
		return
	}
	full := int(body[0])<<16 | int(binary.BigEndian.Uint16(body[1:])) - 4 // The size contains that of the width and the height.
	width, height := int(binary.BigEndian.Uint16(body[3:])), int(binary.BigEndian.Uint16(body[5:]))
	body = body[imageHeaderSize:]
	if len(body) > full || width == 0 || height == 0 || width > d.stream.Width || height > d.stream.Height {
		return
	}
	*object = blurayObject{width: width, height: height, runs: append([]byte(nil), body...), missing: full - len(body)}
}

// readPresentation reads the positions of the images on the screen.
//
// Parameters:
//   - data, size: refer to [blurayDecoder.readPalette].
func (d *blurayDecoder) readPresentation(data []byte, size int) {
	const headerSize, placementSize, croppingSize = 11, 8, 8
	const isCropped, isForced = 0x80, 0x40
	if d.setSize(int(binary.BigEndian.Uint16(data)), int(binary.BigEndian.Uint16(data[2:]))) != nil {
		return
	}
	if state := data[7] >> 6; state != 0 { // The next segments do not use the objects and the palettes before this one.
		clear(d.objects)
		d.palettes = d.palettes[:0]
	}
	d.palette = data[9]
	d.placements = d.placements[:0]
	position := headerSize
	for range min(data[10], mostBlurayPlacements) {
		if size-position < placementSize {
			return
		}
		entry := data[position:]
		o := blurayPlacement{
			object: binary.BigEndian.Uint16(entry), isForced: entry[3]&isForced != 0,
			x: int(binary.BigEndian.Uint16(entry[4:])), y: int(binary.BigEndian.Uint16(entry[6:])),
		}
		if o.x > d.stream.Width || o.y > d.stream.Height {
			o.x, o.y = 0, 0
		}
		d.placements = append(d.placements, o)
		if position += placementSize; entry[3]&isCropped != 0 {
			position += croppingSize
		}
	}
}

// show returns the subtitle, or nil if its palette is missing. A subtitle has no end. The next one, which can be empty, removes it.
//
// Parameters:
//   - start: the time in microseconds.
func (d *blurayDecoder) show(start int64) *avutil.Frame {
	s := &avutil.Subtitle{End: math.MaxUint32}
	if len(d.placements) > 0 {
		palette := d.findPalette(d.palette)
		if palette == nil {
			return nil
		}
		for _, o := range d.placements {
			region := avutil.SubtitleRegion{Pixels: []byte{}, Palette: make([]uint32, len(palette.colors))}
			if !d.forcedOnly || o.isForced {
				copy(region.Palette, palette.colors[:])
			}
			if object := d.objects[o.object]; object != nil {
				region.X, region.Y, region.Forced = o.x, o.y, o.isForced
				if pixels := object.draw(); pixels != nil {
					region.Width, region.Height, region.Linesize, region.Pixels = object.width, object.height, object.width, pixels
				}
			}
			s.Regions = append(s.Regions, region)
		}
	}
	return &avutil.Frame{PTS: start, Subtitle: s}
}

// draw decodes the runs of an image. The result is nil if there are not sufficient runs.
func (o *blurayObject) draw() []byte {
	if o.runs == nil {
		return nil
	}
	position := 0
	// next returns the next byte, or zero at the end of the data.
	next := func() byte {
		position++
		if position > len(o.runs) {
			return 0
		}
		return o.runs[position-1]
	}
	pixels := make([]byte, o.width*o.height)
	rest := pixels
	for lines := 0; position < len(o.runs) && lines < o.height; {
		color, length := next(), 1
		if color == 0 {
			flags := next()
			length = int(flags & 0x3F)
			if flags&0x40 != 0 {
				length = length<<8 | int(next())
			}
			if flags&0x80 != 0 {
				color = next()
			}
		}
		switch {
		case length == 0:
			lines++
		case length <= len(rest):
			fill(rest[:length], color)
			rest = rest[length:]
		}
	}
	if len(rest) > 0 {
		return nil
	}
	return pixels
}
