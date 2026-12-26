// Subtitles with images on Video CDs
// Copyright (c) 2003, 2004 VLC authors and VideoLAN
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

// Ported to Go from modules/codec/cvdsub.c and modules/codec/svcdsub.c in VLC 4.0 (development version).

// Package bitmapsub contains decoders for the subtitles with images on Video CDs and in the cable television of North America.
// These decoders come from VLC.
package bitmapsub

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	registerDisc("cvd_subtitle", "Chaoji Video CD subtitles", func() discFormat { return &chaoji{} })
	registerDisc("svcd_subtitle", "Super Video CD subtitles", func() discFormat { return &super{} })
}

// discColors is the number of colors in an image.
const discColors = 4

// maximumSide is the largest width and height of an image. The images on a disc are not larger than 720x576.
const maximumSide = 2048

// picture is the description of an image.
type picture struct {
	x, y, width, height int
	palette             [discColors]uint32
	duration            uint32 // In milliseconds. It is zero if the image stays until the next one.

	// data contains the rows 0, 2, 4 and so on, and then the other rows. If second is not nil, it contains these other rows.
	data, second []byte
}

// discFormat is a format of the subtitles on a disc.
type discFormat interface {
	// join adds a packet to the subtitle. The result is the full subtitle after its last packet, or nil.
	join(p *avcodec.Packet) ([]byte, error)
	// describe reads the description of the image. The picture has the values of the last image.
	describe(data []byte, p *picture) error
	// run reads the color and the number of equal pixels. If the number is zero, the color fills the remaining row.
	run(r *bitio.Reader) (color byte, count int)
}

// discDecoder is a decoder for subtitles on a disc.
type discDecoder struct {
	discFormat
	stream avcodec.Parameters
	start  int64 // The time of the first packet of the subtitle.
	last   picture
}

// registerDisc adds a decoder.
//
// Parameters:
//   - id: the codec. The decoder has the same name.
//   - longName: the full name.
//   - format: makes a new format.
func registerDisc(id avcodec.ID, longName string, format func() discFormat) {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{Name: string(id), LongName: longName, ID: id, Type: avcodec.Subtitle},
		New: func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
			return &discDecoder{discFormat: format(), stream: *stream, start: avutil.NoTimestamp}, nil
		},
	})
}

// Parameters implements [avcodec.Decoder].
func (d *discDecoder) Parameters() *avcodec.Parameters { return &d.stream }

// Decode implements [avcodec.Decoder].
func (d *discDecoder) Decode(p *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if p == nil {
		return nil
	}
	if p.PTS != avutil.NoTimestamp { // Only the first packet of a subtitle has a time.
		d.start = timeOf(p)
	}
	data, err := d.join(p)
	if data == nil || err != nil {
		return err
	}
	if err := d.describe(data, &d.last); err != nil {
		return err
	}
	region, err := d.last.draw(d.run)
	if err != nil {
		return err
	}
	return emit(newFrame(d.start, d.last.duration, region))
}

// timeOf returns the time of a packet in microseconds.
//
// Parameters:
//   - p: the packet.
func timeOf(p *avcodec.Packet) int64 {
	if p.PTS == avutil.NoTimestamp || p.TimeBase.Num == 0 {
		return avutil.NoTimestamp
	}
	return avutil.RescaleTime(p.PTS, p.TimeBase, avutil.Microseconds)
}

// newFrame returns a frame with one image.
//
// Parameters:
//   - start: the time in microseconds.
//   - duration: the duration in milliseconds. If it is zero, the image stays until the next one.
//   - region: the image.
func newFrame(start int64, duration uint32, region avutil.SubtitleRegion) *avutil.Frame {
	if duration == 0 {
		duration = math.MaxUint32
	}
	return &avutil.Frame{PTS: start, Subtitle: &avutil.Subtitle{End: duration, Regions: []avutil.SubtitleRegion{region}}}
}

// invalid returns an error for incorrect data.
//
// Parameters:
//   - format, values: the text. Refer to [fmt.Sprintf].
func invalid(format string, values ...any) error {
	return fmt.Errorf("%s: %w", fmt.Sprintf(format, values...), avutil.ErrInvalidData)
}

// draw makes the image.
//
// Parameters:
//   - run: refer to [discFormat].
func (p *picture) draw(run func(r *bitio.Reader) (color byte, count int)) (avutil.SubtitleRegion, error) {
	if p.width < 1 || p.height < 1 || p.width > maximumSide || p.height > maximumSide {
		return avutil.SubtitleRegion{}, invalid("a subtitle with the size %dx%d", p.width, p.height)
	}
	pixels := make([]byte, p.width*p.height)
	r := bitio.NewReader(p.data)
	for field := range 2 {
		if field == 1 && p.second != nil {
			r = bitio.NewReader(p.second)
		}
		for y := field; y < p.height && r.Left() > 0; y += 2 {
			for row := pixels[y*p.width:][:p.width]; len(row) > 0; {
				color, count := run(&r)
				if count == 0 || count > len(row) {
					count = len(row)
				}
				for i := range row[:count] {
					row[i] = color
				}
				row = row[count:]
			}
			r.Align()
		}
	}
	return avutil.SubtitleRegion{
		X: p.x, Y: p.y, Width: p.width, Height: p.height, Linesize: p.width, Pixels: pixels, Palette: p.palette[:],
	}, nil
}

// ticksInMillisecond is the number of units in a millisecond for the durations on a disc.
const ticksInMillisecond = 90

// chaoji is the format on a Chaoji Video CD (CVD). A subtitle starts with its size and with the position of the description. The
// image is before the description.
type chaoji struct {
	data []byte
	size int
}

// chaojiHeader is the number of bytes before the image.
const chaojiHeader = 4

// join implements [discFormat].
func (c *chaoji) join(p *avcodec.Packet) ([]byte, error) {
	if len(p.Data) < 1 {
		return nil, invalid("an empty subtitle packet")
	}
	data := p.Data[1:] // The first byte is the number of the stream.
	if p.PTS != avutil.NoTimestamp {
		c.data = nil
	}
	if c.data == nil {
		if p.PTS == avutil.NoTimestamp {
			return nil, nil // The start of this subtitle is missing.
		}
		if len(data) < chaojiHeader {
			return nil, invalid("a subtitle with %d bytes", len(data))
		}
		c.size = int(binary.BigEndian.Uint16(data)) + chaojiHeader
	}
	if c.data = append(c.data, data...); len(c.data) < c.size {
		return nil, nil
	}
	data, c.data = c.data[:c.size], nil
	return data, nil
}

// describe implements [discFormat]. The description is a list of commands with 4 bytes.
func (c *chaoji) describe(data []byte, p *picture) error {
	offset := int(binary.BigEndian.Uint16(data[2:]))
	if offset < chaojiHeader || offset > len(data) {
		return invalid("the description of a subtitle at %d", offset)
	}
	p.data = data[chaojiHeader:offset]
	// position reads a position on the screen.
	position := func(command []byte) (x, y int) {
		return int(command[1]&15)<<6 | int(command[2]>>2), int(command[2]&3)<<8 | int(command[3])
	}
	for rest := data[offset:]; len(rest) >= 4; rest = rest[4:] {
		switch command := rest[0]; command {
		case 0x04:
			p.duration = (uint32(rest[1])<<16 | uint32(rest[2])<<8 | uint32(rest[3])) / ticksInMillisecond
		case 0x17:
			p.x, p.y = position(rest)
		case 0x1F:
			right, bottom := position(rest)
			p.width, p.height = right-p.x+1, bottom-p.y+1
		case 0x24, 0x25, 0x26, 0x27:
			color := &p.palette[command&3]
			*color = *color&alphaMask | toRGB(rest[1], rest[2], rest[3])
		case 0x37:
			levels := binary.BigEndian.Uint16(rest[2:])
			for i := range p.palette {
				p.palette[i] = p.palette[i]&^alphaMask | uint32(levels>>(4*i)&15)*17<<24
			}
		}
	}
	return nil
}

// run implements [discFormat]. 4 bits contain the number of pixels and the color.
func (*chaoji) run(r *bitio.Reader) (color byte, count int) {
	value := r.Bits(4)
	if value == 0 {
		return byte(r.Bits(4) & 3), 0
	}
	// A value with the number zero is not defined. One pixel is the least change to the position.
	return byte(value & 3), max(int(value>>2), 1)
}

// super is the format on a Super Video CD (OGT, overlay graphics and text). The description is before the image.
type super struct {
	data []byte
	next int // The number of the packet that comes next.
}

// join implements [discFormat].
func (s *super) join(p *avcodec.Packet) ([]byte, error) {
	const headerSize, lastPacket = 5, 0x80
	if len(p.Data) < headerSize {
		return nil, invalid("a subtitle packet with %d bytes", len(p.Data))
	}
	number := int(p.Data[2] &^ lastPacket)
	if number == 0 {
		s.data, s.next = nil, 0
	}
	if number != s.next {
		s.next = -1 // A packet is missing. The decoder waits for the next subtitle.
		return nil, nil
	}
	s.data = append(s.data, p.Data[headerSize:]...)
	s.next++
	if p.Data[2]&lastPacket == 0 {
		return nil, nil
	}
	data := s.data
	s.data, s.next = nil, -1
	return data, nil
}

// describe implements [discFormat].
func (*super) describe(data []byte, p *picture) error {
	const (
		hasDuration  = 8
		fixedSize    = 4 + 25 + 2
		paletteStart = 8
	)
	if len(data) < fixedSize {
		return invalid("a subtitle with %d bytes", len(data))
	}
	options, rest := data[2], data[4:]
	p.duration = 0
	if options&hasDuration != 0 {
		p.duration, rest = binary.BigEndian.Uint32(rest)/ticksInMillisecond, rest[4:]
	}
	if len(rest) < 25+4+2 {
		return invalid("the description of a subtitle with %d bytes", len(rest))
	}
	for i, value := range []*int{&p.x, &p.y, &p.width, &p.height} {
		*value = int(binary.BigEndian.Uint16(rest[2*i:]))
	}
	for i := range p.palette {
		entry := rest[paletteStart+4*i:]
		p.palette[i] = uint32(entry[3])<<24 | toRGB(entry[0], entry[2], entry[1])
	}
	command := rest[24]
	if rest = rest[25:]; command != 0 {
		rest = rest[4:] // The duration of a movement on the screen.
	}
	second := int(binary.BigEndian.Uint16(rest))
	p.data = rest[2:]
	if second > len(p.data) {
		return invalid("the second field of a subtitle at %d", second)
	}
	p.second = p.data[second:]
	return nil
}

// run implements [discFormat]. A pixel has 2 bits. After the color 0, 2 bits contain the number of pixels minus 1.
func (*super) run(r *bitio.Reader) (color byte, count int) {
	if color = byte(r.Bits(2)); color != 0 {
		return color, 1
	}
	return 0, int(r.Bits(2)) + 1
}
