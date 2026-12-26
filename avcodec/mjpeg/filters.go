// Bitstream filters for Motion JPEG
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

// Ported to Go from libavcodec/bsf/mjpeg2jpeg.c, mjpega_dump_header.c, jpegapp.c and media100_to_mjpegb.c, and libavcodec/jpegtabs.h in FFmpeg 9.1.

package mjpeg

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	register := func(name string, codec avcodec.ID, options []string, create func(*avcodec.BitstreamFormat, *avutil.Options) (avcodec.BitstreamFilter, error)) {
		avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{Name: name, Codecs: []avcodec.ID{codec}, Options: options, New: create})
	}
	register("mjpeg2jpeg", avcodec.MJPEG, nil, func(*avcodec.BitstreamFormat, *avutil.Options) (avcodec.BitstreamFilter, error) {
		return avcodec.PacketFilter(addTables), nil
	})
	register("mjpegadump", avcodec.MJPEG, nil, func(format *avcodec.BitstreamFormat, _ *avutil.Options) (avcodec.BitstreamFilter, error) {
		return avcodec.PacketFilter(func(p *avcodec.Packet) error { return addOffsets(p, format.Warn) }), nil
	})
	register("jpegapp", avcodec.MJPEG, []string{"sidecar"}, newSegmentWriter)
	register("media100_to_mjpegb", "media100", nil, func(format *avcodec.BitstreamFormat, _ *avutil.Options) (avcodec.BitstreamFilter, error) {
		width, height := format.Width, format.Height
		format.ID = "mjpegb"
		return avcodec.PacketFilter(func(p *avcodec.Packet) error { return convertMedia100(p, width, height) }), nil
	})
}

// errDamaged shows that a packet is not a correct picture.
var errDamaged = fmt.Errorf("the packet is not a correct JPEG picture: %w", avutil.ErrInvalidData)

// jpegStart is the start of a JPEG file: the marker SOI and a segment with the format JFIF.
const jpegStart = "\xFF\xD8" + "\xFF\xE0\x00\x10JFIF\x00\x01\x01\x00\x00\x00\x00\x00\x00\x00"

// UsualTables is a segment with the Huffman tables of the standard. Motion JPEG does not contain them. Before each table is its
// number.
const UsualTables = "\xFF\xC4\x01\xA2" +
	"\x00" +
	"\x00\x01\x05\x01\x01\x01\x01\x01\x01\x00\x00\x00\x00\x00\x00\x00" +
	"\x00\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0A\x0B" +
	"\x01" +
	"\x00\x03\x01\x01\x01\x01\x01\x01\x01\x01\x01\x00\x00\x00\x00\x00" +
	"\x00\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0A\x0B" +
	"\x10" +
	"\x00\x02\x01\x03\x03\x02\x04\x03\x05\x05\x04\x04\x00\x00\x01\x7D" +
	"\x01\x02\x03\x00\x04\x11\x05\x12\x21\x31\x41\x06\x13\x51\x61\x07" +
	"\x22\x71\x14\x32\x81\x91\xA1\x08\x23\x42\xB1\xC1\x15\x52\xD1\xF0" +
	"\x24\x33\x62\x72\x82\x09\x0A\x16\x17\x18\x19\x1A\x25\x26\x27\x28" +
	"\x29\x2A\x34\x35\x36\x37\x38\x39\x3A\x43\x44\x45\x46\x47\x48\x49" +
	"\x4A\x53\x54\x55\x56\x57\x58\x59\x5A\x63\x64\x65\x66\x67\x68\x69" +
	"\x6A\x73\x74\x75\x76\x77\x78\x79\x7A\x83\x84\x85\x86\x87\x88\x89" +
	"\x8A\x92\x93\x94\x95\x96\x97\x98\x99\x9A\xA2\xA3\xA4\xA5\xA6\xA7" +
	"\xA8\xA9\xAA\xB2\xB3\xB4\xB5\xB6\xB7\xB8\xB9\xBA\xC2\xC3\xC4\xC5" +
	"\xC6\xC7\xC8\xC9\xCA\xD2\xD3\xD4\xD5\xD6\xD7\xD8\xD9\xDA\xE1\xE2" +
	"\xE3\xE4\xE5\xE6\xE7\xE8\xE9\xEA\xF1\xF2\xF3\xF4\xF5\xF6\xF7\xF8" +
	"\xF9\xFA" +
	"\x11" +
	"\x00\x02\x01\x02\x04\x04\x03\x04\x07\x05\x04\x04\x00\x01\x02\x77" +
	"\x00\x01\x02\x03\x11\x04\x05\x21\x31\x06\x12\x41\x51\x07\x61\x71" +
	"\x13\x22\x32\x81\x08\x14\x42\x91\xA1\xB1\xC1\x09\x23\x33\x52\xF0" +
	"\x15\x62\x72\xD1\x0A\x16\x24\x34\xE1\x25\xF1\x17\x18\x19\x1A\x26" +
	"\x27\x28\x29\x2A\x35\x36\x37\x38\x39\x3A\x43\x44\x45\x46\x47\x48" +
	"\x49\x4A\x53\x54\x55\x56\x57\x58\x59\x5A\x63\x64\x65\x66\x67\x68" +
	"\x69\x6A\x73\x74\x75\x76\x77\x78\x79\x7A\x82\x83\x84\x85\x86\x87" +
	"\x88\x89\x8A\x92\x93\x94\x95\x96\x97\x98\x99\x9A\xA2\xA3\xA4\xA5" +
	"\xA6\xA7\xA8\xA9\xAA\xB2\xB3\xB4\xB5\xB6\xB7\xB8\xB9\xBA\xC2\xC3" +
	"\xC4\xC5\xC6\xC7\xC8\xC9\xCA\xD2\xD3\xD4\xD5\xD6\xD7\xD8\xD9\xDA" +
	"\xE2\xE3\xE4\xE5\xE6\xE7\xE8\xE9\xEA\xF2\xF3\xF4\xF5\xF6\xF7\xF8" +
	"\xF9\xFA"

// addTables changes a picture of Motion JPEG to a JPEG file.
//
// Parameters:
//   - p: the packet.
func addTables(p *avcodec.Packet) error {
	const leastSize = 12
	data, isPicture := bytes.CutPrefix(p.Data, []byte{0xFF, markerStart})
	if !isPicture || len(p.Data) < leastSize {
		return errDamaged
	}
	if data[0] == 0xFF && data[1] == markerJFIF {
		size := 2 + int(binary.BigEndian.Uint16(data[2:]))
		if size > len(data) {
			return errDamaged
		}
		data = data[size:]
	}
	p.SetBuffer(nil, slices.Concat([]byte(jpegStart), []byte(UsualTables), data))
	return nil
}

// addOffsets adds a segment with the positions of the other segments. QuickTime needs it for the codec Motion JPEG A.
//
// Parameters:
//   - p: the packet.
//   - warn: gets a message if the packet already has the segment.
func addOffsets(p *avcodec.Packet, warn func(string)) error {
	const (
		tag     = "mjpg"
		added   = 44 // The number of bytes that the filter adds.
		tagFrom = 8  // The position of the tag after the marker.
	)
	var tables, huffman, frame uint32
	order := binary.BigEndian
	for i := 0; i < len(p.Data)-1; i++ {
		if p.Data[i] != 0xFF {
			continue
		}
		position := uint32(i + added + 2) // After the marker.
		switch p.Data[i+1] {
		case markerQuantizer:
			tables = position
		case markerHuffman:
			huffman = position
		case markerFirstFrame:
			frame = position
		case markerAPP1:
			if bytes.HasPrefix(p.Data[min(i+tagFrom, len(p.Data)):], []byte(tag)) {
				warn("the packet already has the format of Motion JPEG A")
				return nil
			}
		case markerScan:
			if i+4 > len(p.Data) {
				return errDamaged
			}
			size := uint32(len(p.Data) + added)
			data := append(make([]byte, 0, size), 0xFF, markerStart, 0xFF, markerAPP1, 0, added-2, 0, 0, 0, 0)
			data = append(data, tag...)
			// These are the size of the field, its size with padding, and the position of the second field.
			for _, v := range []uint32{size, size, 0, tables, huffman, frame, position, position + uint32(order.Uint16(p.Data[i+2:]))} {
				data = order.AppendUint32(data, v)
			}
			p.SetBuffer(nil, append(data, p.Data[2:]...))
			return nil
		}
	}
	return fmt.Errorf("the packet has no scan: %w", avutil.ErrInvalidData)
}

// segmentWriter adds segments from a list to the pictures.
type segmentWriter struct {
	records []byte // Before the segments for each packet is their size, in 4 bytes.
	number  int64
	err     error // The first error in the list. The position of the next segments is then not known.
}

// newSegmentWriter makes the filter jpegapp.
//
// Parameters:
//   - options: refer to [avcodec.BitstreamFilterDescriptor].
func newSegmentWriter(_ *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	w := &segmentWriter{records: avutil.Option(options, "sidecar", nil, hex.DecodeString)}
	if len(w.records) == 0 {
		return nil, errors.New("option sidecar is required")
	}
	return avcodec.PacketFilter(w.filter), nil
}

// next returns the segments for the next packet.
func (w *segmentWriter) next() (record []byte, err error) {
	const mostSize = 16 << 20
	invalid := func(format string, values ...any) ([]byte, error) {
		return nil, fmt.Errorf("jpegapp: %s: %w", fmt.Sprintf(format, values...), avutil.ErrInvalidData)
	}
	if len(w.records) == 0 {
		return invalid("no sidecar record for packet %d", w.number)
	}
	if len(w.records) < 4 {
		return invalid("truncated length prefix")
	}
	size := int64(binary.BigEndian.Uint32(w.records))
	rest := w.records[4:]
	if size > mostSize {
		return invalid("record length %d too large", size)
	}
	if size > int64(len(rest)) {
		return invalid("truncated record payload")
	}
	record, w.records = rest[:size], rest[size:]
	for data := record; len(data) > 0; {
		segment := segmentSize(data)
		if segment == 0 {
			return invalid("payload is not a sequence of APP0..APP15 segments")
		}
		data = data[segment:]
	}
	return record, nil
}

// segmentSize returns the number of bytes in a segment for an application. The result is zero if the segment is not correct.
//
// Parameters:
//   - data: the data that start with the segment.
func segmentSize(data []byte) int {
	if len(data) < 4 || data[0] != 0xFF || data[1] < markerJFIF || data[1] > markerAPP15 {
		return 0
	}
	size := int(binary.BigEndian.Uint16(data[2:]))
	if size < 2 || 2+size > len(data) {
		return 0
	}
	return 2 + size
}

// filter adds segments to one packet.
//
// Parameters:
//   - p: the packet.
func (w *segmentWriter) filter(p *avcodec.Packet) error {
	var record []byte
	if w.err == nil {
		record, w.err = w.next()
	}
	w.number++
	if w.err != nil {
		return w.err
	}
	data, isPicture := bytes.CutPrefix(p.Data, []byte{0xFF, markerStart})
	if !isPicture {
		return errDamaged
	}
	if len(record) == 0 {
		return nil
	}
	if isJFIF := []byte{0xFF, markerJFIF}; bytes.HasPrefix(record, isJFIF) && bytes.HasPrefix(data, isJFIF) {
		// The new segment replaces the old one.
		size := segmentSize(data)
		if size == 0 {
			return errDamaged
		}
		data = data[size:]
	}
	p.SetBuffer(nil, slices.Concat([]byte{0xFF, markerStart}, record, data))
	return nil
}

// convertMedia100 changes a packet of Media 100 to Motion JPEG B. A packet has two fields. In the source, each field has two
// quantizer matrices with 4 bytes for each number.
//
// Parameters:
//   - p: the packet.
//   - width, height: the size of the picture.
func convertMedia100(p *avcodec.Packet, width, height int) error {
	const (
		matrices  = 2
		number    = 4 // The bytes before the matrices, and in each number.
		skipped   = 8 // The bytes between the matrices and the picture.
		headSize  = number + matrices*64*number + skipped
		separator = "\x00\x00\x00\x01"
	)
	rest := p.Data
	if len(rest) < headSize {
		return errDamaged
	}
	first := len(rest)
	if i := bytes.Index(rest[headSize:], []byte(separator)); i >= 0 {
		first = headSize + i
	}
	if len(rest)-first < headSize {
		return fmt.Errorf("the packet has no second field: %w", avutil.ErrInvalidData)
	}
	order := binary.BigEndian
	var out []byte
	for i, field := range [][]byte{rest[:first], rest[first:]} {
		start := len(out)
		position := func() uint32 { return uint32(len(out) - start) }
		out = append(out, "\x00\x00\x00\x00mjpg"...)
		out = append(out, make([]byte, 32)...) // The sizes and the positions, which the function writes later.

		frame := position()
		out = append(out, 0, 17, 8)
		out = order.AppendUint16(order.AppendUint16(out, uint16(height/2)), uint16(width))
		out = append(out, 3, 1, 0x21, 0, 2, 0x11, 1, 3, 0x11, 1)
		scan := position()
		out = append(out, 0, 12, 3, 1, 0, 2, 0x11, 3, 0x11, 0, 0, 0)
		tables := position()
		out = append(out, 0, 132)
		for k := range matrices {
			out = append(out, byte(k))
			for j := range 64 {
				out = append(out, field[number+(64*k+j)*number+number-1]) // The low byte of the number.
			}
		}
		contents := position()
		out = append(out, field[headSize:]...)
		out = append(out, make([]byte, 8)...)

		size, next := position(), position()
		if i > 0 {
			next = 0
		}
		header := out[start+8:]
		for j, v := range []uint32{size, size, next, tables, 0, frame, scan, contents} {
			order.PutUint32(header[4*j:], v)
		}
	}
	p.SetBuffer(nil, out)
	return nil
}
