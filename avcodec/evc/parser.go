// Parser for EVC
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

// Ported to Go from libavcodec/evc_parser.c in FFmpeg 9.1.

package evc

import (
	"encoding/binary"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "evc", Codecs: []avcodec.ID{avcodec.EVC}, New: func() avcodec.FrameParser { return &parser{} },
	})
}

// reader reads the headers of a stream.
type reader struct {
	sets  sets
	order order
}

// read reads a unit. The result h is the header of a slice, or nil for other units.
//
// Parameters:
//   - unit: the unit.
func (d *reader) read(unit []byte) (h *slice, kind int, err error) {
	kind, ok := UnitType(unit)
	if !ok {
		return nil, 0, invalid("header of a unit")
	}
	r := bitio.NewReader(unit[HeaderSize:])
	switch kind {
	case UnitSPS:
		err = d.sets.addSPS(&r)
	case UnitPPS:
		err = d.sets.addPPS(&r)
	case UnitSlice, UnitKeySlice:
		isKey := kind == UnitKeySlice
		s, err := d.sets.readSlice(&r, isKey)
		if err != nil {
			return nil, kind, err
		}
		if layer := int(unit[0]&1<<2 | unit[1]>>6); !d.order.next(&s, isKey, layer) {
			return nil, kind, invalid("temporal layer of a slice")
		}
		return &s, kind, nil
	}
	return nil, kind, err
}

// nextUnit returns the first unit of a packet and the data after it. The result unit is nil if the size of the unit is not correct.
//
// Parameters:
//   - data: the packet. Each unit has its size before it.
func nextUnit(data []byte) (unit, rest []byte) {
	if len(data) < SizeBytes {
		return nil, nil
	}
	size := int64(binary.BigEndian.Uint32(data))
	if data = data[SizeBytes:]; size == 0 || size > int64(len(data)) {
		return nil, nil
	}
	return data[:size], data[size:]
}

// parser reads the headers of the pictures. It does not find their limits: each packet must contain one full picture.
type parser struct {
	reader
	started bool
}

// Parse implements [avcodec.FrameParser].
func (e *parser) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	p.Structure, p.Key = avcodec.StructureFrame, avcodec.KeyNo
	if !e.started && len(stream.Extradata) > 0 {
		e.started = true
		e.readRecord(p, stream, stream.Extradata)
	}
	for rest := data; len(rest) > 0; {
		var unit []byte
		if unit, rest = nextUnit(rest); unit == nil || !e.readUnit(p, stream, unit) {
			return nil, len(data)
		}
	}
	return data, len(data)
}

// readRecord reads the parameter sets in the configuration record evcC. It stops at the first unit that is not correct.
//
// Parameters:
//   - p, stream: refer to [avcodec.FrameParser].
//   - record: the record.
func (e *parser) readRecord(p *avcodec.Parser, stream *avcodec.Parameters, record []byte) {
	const start = 18 // The position of the first list of units.
	if len(record) < start || record[0] != 1 || record[start-2]&3 == 2 {
		return
	}
	rest := record[start:]
	for range record[start-1] {
		if len(rest) < 3 {
			return
		}
		kind, count := int(rest[0]&0x3F), int(binary.BigEndian.Uint16(rest[1:]))
		rest = rest[3:]
		isUsed := slices.Contains([]int{UnitSPS, UnitPPS, UnitAPS, UnitMessages}, kind)
		for unit := range nal.SizedUnits(rest, 2) {
			if count == 0 {
				break
			}
			count--
			rest = rest[2+len(unit):]
			if isUsed && !e.readUnit(p, stream, unit) {
				return
			}
		}
		if count > 0 {
			return
		}
	}
}

// formats gives the pixel formats for each bit depth. The index is the number of the chroma format.
var formats = map[int][4]avutil.PixelFormat{
	8: {avutil.PixelFormatGRAY8, avutil.PixelFormatYUV420P, avutil.PixelFormatYUV422P, avutil.PixelFormatYUV444P},
	9: {avutil.PixelFormatGRAY9LE, avutil.PixelFormatYUV420P9LE, avutil.PixelFormatYUV422P9LE, avutil.PixelFormatYUV444P9LE},
	10: {
		avutil.PixelFormatGRAY10LE, avutil.PixelFormatYUV420P10LE, avutil.PixelFormatYUV422P10LE, avutil.PixelFormatYUV444P10LE,
	},
	12: {
		avutil.PixelFormatGRAY12LE, avutil.PixelFormatYUV420P12LE, avutil.PixelFormatYUV422P12LE, avutil.PixelFormatYUV444P12LE,
	},
	14: {
		avutil.PixelFormatGRAY14LE, avutil.PixelFormatYUV420P14LE, avutil.PixelFormatYUV422P14LE, avutil.PixelFormatYUV444P14LE,
	},
	16: {
		avutil.PixelFormatGRAY16LE, avutil.PixelFormatYUV420P16LE, avutil.PixelFormatYUV422P16LE, avutil.PixelFormatYUV444P16LE,
	},
}

// readUnit reads a unit and sets the fields that describe the picture. The result is false if the unit is not correct.
//
// Parameters:
//   - p, stream: refer to [avcodec.FrameParser].
//   - unit: the unit.
func (e *parser) readUnit(p *avcodec.Parser, stream *avcodec.Parameters, unit []byte) bool {
	h, kind, err := e.read(unit)
	if h == nil || err != nil {
		return err == nil
	}
	s := h.sps
	p.CodedWidth, p.CodedHeight = s.Width, s.Height
	p.Width, p.Height = s.Width-s.left-s.right, s.Height-s.top-s.bottom
	p.Format = avutil.PixelNone
	if list, ok := formats[s.ColorDepth]; ok {
		p.Format = list[s.Chroma]
	}
	switch h.kind {
	case sliceB:
		p.Picture = avutil.PictureB
	case sliceP:
		p.Picture = avutil.PictureP
	case sliceI:
		p.Picture = avutil.PictureI
	default:
		p.Picture = avutil.PictureUnknown
	}
	stream.Profile = avcodec.KnownGrade(s.Profile)
	if !s.hasTiming || s.rate.Num > 0 {
		stream.FrameRate = s.rate
	}
	if p.Key = avcodec.KeyNo; kind == UnitKeySlice {
		p.Key = avcodec.KeyYes
	}
	p.Number = e.order.position
	return true
}
