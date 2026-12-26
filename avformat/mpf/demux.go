// Demuxer for JPEG files with several pictures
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

// Ported to Go from libavformat/jpegmpfdec.c in FFmpeg 9.1.

// Package mpf reads and writes JPEG files with several pictures, as in the Multi-Picture Format of cameras (CIPA DC-007). A
// frequent use is a picture with a gain map, which changes the brightness for a display with a high dynamic range.
package mpf

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/exif"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var big = binary.BigEndian

const (
	jpegStart = "\xFF\xD8"

	// These are the texts at the start of the segments that the package uses.
	indexMark   = "MPF\x00"
	gainMapMark = "urn:iso:std:iso:ts:21496:-1\x00"

	versionSize = 4 // The size of the version numbers in the data of a gain map.
)

// These are the markers of JPEG.
const (
	markerTemporary = 0x01
	markerRestart   = 0xD0 // The first marker without a size.
	markerEnd       = 0xD9
	markerScan      = 0xDA
	markerAPP0      = 0xE0
	markerAPP1      = 0xE1
	markerAPP2      = 0xE2
	markerFill      = 0xFF
)

// These are the bits in the attributes of a picture, and the types of pictures.
const (
	isParent   = 1 << 31 // A different picture depends on this one.
	isChild    = 1 << 30 // The picture depends on a different one.
	formatBits = 7 << 24 // The value for JPEG is zero.
	typeBits   = 0xFFFFFF
	classBits  = 0xFF0000

	typeUndefined      = 0
	typeLargeThumbnail = 0x010000
	typeMultiFrame     = 0x020000 // Pictures for a panorama, or from different positions.
	typePrimary        = 0x030000
	typeOriginal       = 0x040000
	typeGainMap        = 0x050000
)

// These are the tags in the index, which has the format of a TIFF directory.
const (
	tagVersion = 0xB000
	tagCount   = 0xB001
	tagEntries = 0xB002

	entrySize = 16
)

func init() {
	const codec, name, longName = "mjpeg", "jpeg_mpf", "JPEG Multi-Picture Format"
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: name, LongName: longName, Extensions: []string{"mpo"}, Options: []string{"framerate", "loop"}},
		ProbeFile:  probe, Open: id3.WithTags(open),
	})
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: name, LongName: longName, Extensions: []string{"jpg", "jpeg"}},
		VideoCodec: codec, OnlyUsualCodecs: true, NoTimestamps: true, NoDimensions: true, New: newMuxer,
	})
}

var (
	errIncomplete = fmt.Errorf("the header of the JPEG data is not complete: %w", avutil.ErrInvalidData)
	errMalformed  = fmt.Errorf("a marker in the header of the JPEG data is not correct: %w", avutil.ErrInvalidData)
)

// walk reads the segments of a JPEG header until the start of the compressed data.
//
// Parameters:
//   - next: returns the next bytes. The result is nil if the data ends before the last byte.
//   - visit: receives the marker and the contents of each segment. An error stops the function.
//
// The error is errIncomplete if the data ends too early.
func walk(next func(size int) []byte, visit func(marker byte, data []byte) error) error {
	for {
		b := next(1)
		if b == nil {
			return errIncomplete
		}
		marker := b[0]
		if marker != markerFill {
			return errMalformed
		}
		for marker == markerFill {
			if b = next(1); b == nil {
				return errIncomplete
			}
			marker = b[0]
		}
		if marker == markerScan || marker == markerTemporary || marker >= markerRestart && marker <= markerEnd {
			return nil
		}
		if b = next(2); b == nil {
			return errIncomplete
		}
		size := int(big.Uint16(b)) - 2
		if size < 0 {
			return errMalformed
		}
		data := next(size)
		if data == nil {
			return errIncomplete
		}
		if err := visit(marker, data); err != nil {
			return err
		}
	}
}

// cursor gives the parts of data in sequence.
type cursor struct {
	data     []byte
	position int
}

// next returns the next bytes. The result is nil if there are not sufficient bytes.
//
// Parameters:
//   - size: the number of bytes.
func (c *cursor) next(size int) []byte {
	if size > len(c.data)-c.position {
		return nil
	}
	c.position += size
	return c.data[c.position-size : c.position]
}

func probe(name string, start []byte) int {
	if !bytes.HasPrefix(start, []byte(jpegStart)) {
		return 0
	}
	errFound := errors.New("found")
	c := cursor{start, len(jpegStart)}
	switch walk(c.next, func(marker byte, data []byte) error {
		// Only the first picture of a file has the short data of a gain map. A gain map in its own file has all data.
		isBase := bytes.HasPrefix(data, []byte(gainMapMark)) && len(data) == len(gainMapMark)+versionSize
		if marker == markerAPP2 && (isBase || bytes.HasPrefix(data, []byte(indexMark))) {
			return errFound
		}
		return nil
	}) {
	case errFound:
		return avformat.ProbeScoreExtension + 10
	case errIncomplete:
		if avformat.HasExtension(name, "mpo") {
			return avformat.ProbeScoreExtension + 5
		}
		return avformat.ProbeUndecided
	}
	return 0
}

// picture is one picture in the file.
type picture struct {
	stream      *avformat.Stream
	start, size int64
	kind        uint32
	index       int  // The position in the index of the file.
	child       bool // The picture depends on a different one.
}

// demuxer reads the pictures. Each one is a stream with one packet.
type demuxer struct {
	in        *avformat.Input
	fileStart int64
	pictures  []picture // They have the sequence of their positions.
	next      int       // The next picture.
	first     int       // The position in the list of the picture at the start of the file, or -1.
	time      int64     // The number of times that the program returned all pictures.
	loop      bool
	header    []byte // The start of the first picture. It is nil after the program returned the picture.

	hasGainMap bool
	unlimited  bool // The size of the file is not known, and it has only one picture.
}

// open reads the header of the first picture, which has the index of all pictures.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{in: in, fileStart: in.Reader.Tell(), first: -1, loop: options.Bool("loop", false)}
	rate := avutil.Option(options, "framerate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate)
	if err := options.Err(); err != nil {
		return nil, err
	}
	next := func(size int) []byte {
		data, err := in.Reader.Bytes(int64(size))
		if err != nil {
			return nil
		}
		d.header = append(d.header, data...)
		return data
	}
	if string(next(len(jpegStart))) != jpegStart {
		return nil, fmt.Errorf("this is not a JPEG file: %w", avutil.ErrInvalidData)
	}
	if err := walk(next, d.readSegment); err != nil {
		return nil, err
	}
	if d.pictures == nil {
		// The file is usual JPEG data for the decoder.
		size := in.Reader.Size() - d.fileStart
		if d.unlimited = size <= 0; d.unlimited {
			size = int64(len(d.header))
		}
		d.first, d.pictures = 0, []picture{{kind: typePrimary, start: d.fileStart, size: size}}
	}
	if d.first < 0 {
		return nil, fmt.Errorf("the index does not have the first picture: %w", avutil.ErrInvalidData)
	}
	if other := 1 - d.first; options.Compliance() < avutil.ComplianceStrict && d.hasGainMap && len(d.pictures) == 2 &&
		d.pictures[other].kind == typeUndefined {
		d.pictures[other].kind = typeGainMap // The library libultrahdr does not write the type.
	}
	if err := d.addStreams(rate); err != nil {
		return nil, err
	}
	return d, d.sort()
}

// readSegment reads a segment of the header.
//
// Parameters:
//   - marker: the marker.
//   - data: the contents.
func (d *demuxer) readSegment(marker byte, data []byte) error {
	switch {
	case marker != markerAPP2:
	case bytes.HasPrefix(data, []byte(gainMapMark)):
		d.hasGainMap = true
	case bytes.HasPrefix(data, []byte(indexMark)):
		if d.pictures != nil {
			return d.report("the file has more than one index")
		}
		index := data[len(indexMark):]
		return d.readIndex(index, d.fileStart+int64(len(d.header)-len(index)))
	}
	return nil
}

// report writes a warning. It returns an error if the user selected this with the option for the detection of errors.
//
// Parameters:
//   - message: the warning.
func (d *demuxer) report(message string) error {
	if d.in.Detection&avformat.DetectExplode != 0 {
		return fmt.Errorf("%s: %w", message, avutil.ErrInvalidData)
	}
	d.in.Warn(message)
	return nil
}

// readIndex reads the list of pictures.
//
// Parameters:
//   - data: the index.
//   - base: the position of the index. The positions of the pictures are relative to it.
func (d *demuxer) readIndex(data []byte, base int64) error {
	directory, err := exif.Parse(data, exif.TIFF)
	if err != nil {
		return err
	}
	number, entries := directory.Get(tagCount), directory.Get(tagEntries)
	if number == nil || number.Type != exif.Long || len(number.Data) != 4 || entries == nil || entries.Type != exif.Undefined {
		return fmt.Errorf("the index of the pictures is not correct: %w", avutil.ErrInvalidData)
	}
	count := number.Integers()[0]
	if count == 0 || count*entrySize > int64(len(entries.Data)) {
		return fmt.Errorf("invalid number of images: %d: %w", count, avutil.ErrInvalidData)
	}
	order := binary.ByteOrder(big)
	if bytes.HasPrefix(data, []byte("II")) {
		order = binary.LittleEndian
	}
	d.pictures = make([]picture, 0, count)
	for i := range int(count) {
		entry := entries.Data[i*entrySize:]
		attributes, size, offset := order.Uint32(entry), order.Uint32(entry[4:]), order.Uint32(entry[8:])
		if attributes&formatBits != 0 {
			message := fmt.Sprintf("the format 0x%x of image %d is not supported", attributes&formatBits, i)
			if offset == 0 {
				return fmt.Errorf("%s: %w", message, avutil.ErrInvalidData)
			}
			if err := d.report(message); err != nil {
				return err
			}
			continue
		}
		start := base + int64(offset)
		if offset == 0 {
			if d.first >= 0 {
				return fmt.Errorf("the index has two first pictures: %w", avutil.ErrInvalidData)
			}
			d.first, start = len(d.pictures), d.fileStart
		}
		d.pictures = append(d.pictures, picture{
			index: i, start: start, size: int64(size), kind: attributes & typeBits, child: attributes&isChild != 0,
		})
	}
	return nil
}

// addStreams adds a stream for each picture.
//
// Parameters:
//   - rate: the frame rate.
func (d *demuxer) addStreams(rate avutil.Rational) error {
	for i := range d.pictures {
		s := d.in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: "mjpeg"}, rate)
		s.SetTimeBase(64, int64(rate.Den), int64(rate.Num))
		d.pictures[i].stream = s
	}
	base := d.pictures[d.first].stream
	for i := range d.pictures {
		p := &d.pictures[i]
		s := p.stream
		s.Code = p.index
		s.AverageRate, s.BaseRate = rate, rate
		if i == d.first {
			s.Disposition |= avformat.DispositionDefault
		}
		class := p.kind & classBits
		if p.child || class == typeLargeThumbnail || class == typeOriginal || class == typeGainMap {
			s.Disposition |= avformat.DispositionDependent
		}
		if d.unlimited {
			s.Parsing = avformat.ParseFull
		}
		switch class {
		case typeLargeThumbnail, typeMultiFrame, typePrimary, typeOriginal:
		case typeGainMap:
			if i == d.first {
				return fmt.Errorf("the first image cannot be a gain map: %w", avutil.ErrInvalidData)
			}
			d.in.AddGroup(0, &avformat.LayeredVideo{Kind: avformat.LayerGainMap, Enhancement: 1}).AddStreams(base, s)
		default:
			if !p.child {
				d.in.Warn(fmt.Sprintf("the type 0x%06x of image %d is not known, and the image can be independent", p.kind, p.index))
			}
		}
	}
	return nil
}

// sort puts the pictures in the sequence of their positions, and corrects sizes that are too large.
func (d *demuxer) sort() error {
	slices.SortFunc(d.pictures, func(a, b picture) int { return cmp.Or(cmp.Compare(a.start, b.start), a.index-b.index) })
	for i := range len(d.pictures) - 1 {
		p, next := &d.pictures[i], &d.pictures[i+1]
		if next.start < p.start+p.size {
			if err := d.report(fmt.Sprintf("image %d and image %d use the same data", p.index, next.index)); err != nil {
				return err
			}
			p.size = next.start - p.start
		}
	}
	return nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	if d.next == len(d.pictures) && d.loop && !d.unlimited {
		d.next = 0
		d.time++
	}
	if d.next == len(d.pictures) {
		if !d.unlimited {
			return io.EOF
		}
		err := r.ReadPacket(p, 4096)
		p.Corrupt = false
		return err
	}
	picture := &d.pictures[d.next]
	d.next++
	if picture.size > math.MaxInt32 {
		return fmt.Errorf("the image has %d bytes: %w", picture.size, avutil.ErrInvalidData)
	}
	if d.header != nil {
		p.Position = d.fileStart
		p.SetBuffer(nil, d.header[:min(len(d.header), int(picture.size))])
		d.header = nil
	} else {
		if err := r.SeekTo(picture.start); err != nil {
			return err
		}
	}
	if left := int(picture.size) - len(p.Data); left > 0 {
		read := r.AppendPacket
		if len(p.Data) == 0 {
			read = r.ReadPacket
		}
		if err := read(p, left); err != nil && len(p.Data) == 0 {
			return err
		}
	}
	p.Stream, p.PTS, p.DTS, p.Duration, p.Key = picture.stream.Index, d.time, d.time, 1, true
	return nil
}

// Seek implements [avformat.Seeker]. All pictures have the same time.
//
// Parameters:
//   - s: the stream.
//   - time: the time.
//   - flags: they have no effect.
func (d *demuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	if d.unlimited || time < 0 || !d.loop && time > 0 {
		return avutil.ErrUnsupported
	}
	if d.header == nil {
		if err := d.in.Reader.SeekTo(d.pictures[0].start); err != nil {
			return err
		}
	}
	d.next, d.time = 0, time
	return nil
}
