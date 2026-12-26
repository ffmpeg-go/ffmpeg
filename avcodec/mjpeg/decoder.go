// Motion JPEG decoder
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2003 Alex Beregszaszi
// Copyright (c) 2003-2004 Michael Niedermayer
// Support for external huffman table, various fixes (AVID workaround), aspecting, new decode_frame mechanism and apple mjpeg-b support by Alex Beregszaszi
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

// Ported to Go from libavcodec/mjpegdec.c, libavcodec/mjpegdec.h and libavcodec/mjpegdec_common.c in FFmpeg 9.1.

package mjpeg

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/exif"
	"github.com/avsuite-go/ffmpeg/avcodec/jpegls"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	register := func(name, longName string, setup func(d *decoder) (picture.Reader, error)) {
		picture.Register(avcodec.Descriptor{Name: name, LongName: longName},
			func(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
				return setup(newDecoder(stream))
			})
	}
	usual := func(d *decoder) (picture.Reader, error) { return d, nil }
	picture.Register(avcodec.Descriptor{Name: "mjpeg", LongName: "MJPEG (Motion JPEG)", Options: []string{"extern_huff"}},
		func(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
			d := newDecoder(stream)
			if options.Bool("extern_huff", false) && len(stream.Extradata) > 0 {
				d.segment = bitio.NewBytes(stream.Extradata)
				if d.readHuffman() != nil {
					d.useUsualTables()
				}
			}
			return d, nil
		})
	register("jpegls", "JPEG-LS", usual)
	register("thp", "Nintendo Gamecube THP video", func(d *decoder) (picture.Reader, error) {
		d.raw, d.alignRestart = true, true
		return d, nil
	})
	register("mjpegb", "Apple MJPEG-B", func(d *decoder) (picture.Reader, error) {
		d.raw = true
		return &offsetDecoder{decoder: d}, nil
	})
	register("media100", "Media 100", func(d *decoder) (picture.Reader, error) {
		d.raw = true
		return &offsetDecoder{decoder: d, isMedia100: true, width: d.Stream.Width, height: d.Stream.Height}, nil
	})
	register("sp5x", "Sunplus JPEG (SP5X)", func(d *decoder) (picture.Reader, error) { return &shortDecoder{decoder: d}, nil })
	register("amv", "AMV Video", func(d *decoder) (picture.Reader, error) {
		d.flipped = true
		return &shortDecoder{decoder: d, isEscaped: true}, nil
	})
	register("smvjpeg", "SMV JPEG", newStackDecoder)
	register("mxpeg", "Mobotix MxPEG video", func(d *decoder) (picture.Reader, error) { return &partialDecoder{decoder: d}, nil })
}

// mostComponents is the largest number of components in a picture.
const mostComponents = 4

// component is a part of the picture that has its own samples, such as the luma.
type component struct {
	id              byte
	h, v            int // The size in blocks of the part that belongs to one group of blocks (MCU).
	quantizer       int // The number of the table.
	widen, heighten int // Refer to [decoder.enlarge].

	// These fields are for progressive pictures.
	blocks   []blocks.Block
	last     []uint8 // For each block, the position of the last coefficient that is not zero.
	inRow    int     // The number of blocks in a row.
	finished uint64  // A bit for each coefficient that the packet contains.
}

// scanComponent has the properties of a component in a scan.
type scanComponent struct {
	index     int // The number of the component.
	blocks    int // The number of blocks in a group.
	h, v      int
	dc, ac    int // The numbers of the Huffman tables.
	quantizer *[64]uint16
	predicted int32 // The last DC coefficient.
}

// decoder decodes pictures of all types of JPEG. The other decoders of the package contain it.
type decoder struct {
	picture.Base
	raw          bool // The data of a scan has no markers.
	alignRestart bool // A restart only goes to the next byte.
	isBayer      bool // The picture is from a sensor, and is a part of a DNG file.
	stacked      int  // If it is not zero, a picture contains this number of frames, one below the other.

	segment bitio.Bytes // The packet after the current marker.
	size    int         // The size of the packet.
	bits    bitio.Reader
	buffer  []byte // The data of a scan without the markers.
	block   blocks.Block

	quantizers [4][64]uint16
	dc, ac     [4]*huffman

	// These fields are from the header of the picture.
	width, height       int // For a picture with two fields, it is the size of a field.
	depth               int // The number of bits in a sample.
	components          []component
	h, v                int // The largest values of the components.
	lossless, isLS      bool
	progressive         bool
	isRGB               bool // For a lossless picture.
	reversible, pegasus bool // The two types of reversible color transform.

	// These fields are from the segments for programs.
	adobe              int // The color transform, or -1.
	transform          int // The color transform in the segment "xfrm".
	isLimited, flipped bool
	isMultiscope       bool
	stereo             *avcodec.Stereo3D
	gainMap            *avcodec.GainMap
	properties         *exif.Directory
	profile            [][]byte
	profileParts       int
	thresholds         jpegls.Thresholds
	paletteIndex       int
	needsPalette       int
	lines              int // The number of rows of JPEG-LS data in the packet.
	state              jpegls.State
	bottomIsFirst      bool
	isInterlaced       bool
	isBottom           bool
	started            bool // There was a picture header in the stream.
	streamHeight       int  // The height from the container.
	codedWidth         int  // The size of the frame. The size in the stream can be smaller.
	codedHeight        int

	frame    *avutil.Frame
	isOpen   bool // The frame is not complete.
	scans    int  // The number of scans in the picture.
	decoded  int  // The number of components in the scans of the picture.
	restarts int  // The number of groups between two restarts, or zero.
	left     int  // The number of groups before the next restart.

	// These fields are from the header of the scan.
	scan              []scanComponent
	first, end        int // The first and the last coefficient, or the parameters of a lossless scan.
	high, low         int // The position of the bits in progressive pictures.
	groupsInRow, rows int
	skip              int    // The number of bytes between the header and the data.
	changed           []byte // If it is not nil, it has one bit for each group. A zero means that the frame reference has the group.
	reference         *avutil.Frame
	isPartial         bool // Pictures can have more scans than components.
	previousRow       [][mostComponents]uint16
	emptyLine         []byte
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters) *decoder {
	d := &decoder{Base: picture.NewBase(stream), streamHeight: stream.Height, adobe: -1}
	d.Stream.Color.Location = avutil.ChromaCenter
	d.Stream.Color.Space = avutil.SpaceBT470BG
	d.useUsualTables()
	order := stream.FieldOrder
	d.bottomIsFirst = order == avcodec.FieldBottomBottom || order == avcodec.FieldUnknown && d.Tag() == "MJPG"
	if e := stream.Extradata; len(e) > 8 && binary.LittleEndian.Uint32(e) == 0x2C && binary.LittleEndian.Uint32(e[4:]) == 0x18 {
		d.readAvid(e)
	}
	return d
}

// useUsualTables sets the Huffman tables of the standard.
func (d *decoder) useUsualTables() {
	d.segment = bitio.NewBytes([]byte(usualTables[2:]))
	if err := d.readHuffman(); err != nil {
		panic(err)
	}
}

// readAvid finds the order of the fields in the data of Avid.
//
// Parameters:
//   - data: the data.
func (d *decoder) readAvid(data []byte) {
	if len(data) > 12 && (data[12] == 1 || data[12] == 2) {
		d.bottomIsFirst = data[12] == 1 // NTSC is 1, and PAL is 2.
	}
}

// Close implements [avcodec.Closer].
func (d *decoder) Close() { d.setFrame(nil) }

// setFrame replaces the current frame.
//
// Parameters:
//   - f: the new frame, or nil.
func (d *decoder) setFrame(f *avutil.Frame) {
	if d.frame != nil {
		d.frame.Release()
	}
	d.frame = f
}

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	return d.read(packet.Data)
}

// errAgain shows that the decoder must read the packet again, because the picture needs a palette.
var errAgain = errors.New("the picture has a palette")

// read decodes a picture.
//
// Parameters:
//   - data: the packet.
func (d *decoder) read(data []byte) (*avutil.Frame, error) {
	d.needsPalette, d.lines, d.size, d.adobe = 0, 0, len(data), -1
	d.properties, d.stereo, d.gainMap, d.profile, d.profileParts = nil, nil, nil, nil, 0
	isComplete, err := d.readSegments(data)
	if errors.Is(err, errAgain) {
		isComplete, err = d.readSegments(data)
	}
	if err != nil {
		return nil, err
	}
	if !isComplete {
		return nil, picture.Invalid("the packet has no complete picture")
	}
	d.isOpen = false
	d.finish()
	return d.frame.Take(), nil
}

// readSegments reads the packet to the end of the picture. The result is false if there is no complete picture.
//
// Parameters:
//   - data: the packet.
func (d *decoder) readSegments(data []byte) (isComplete bool, err error) {
	for {
		marker, start := findMarker(data)
		if marker == 0 {
			break
		}
		d.segment = bitio.NewBytes(data[start:])
		if isComplete, err = d.readSegment(marker); isComplete || err != nil {
			return isComplete, err
		}
		data = d.segment.Rest()
	}
	if !d.isOpen || d.scans == 0 {
		return false, nil
	}
	return d.endPicture(), nil
}

// findMarker returns the next marker, or zero, and the position after it.
//
// Parameters:
//   - data: the data.
func findMarker(data []byte) (marker byte, end int) {
	for i := 0; i < len(data); {
		n := bytes.IndexByte(data[i:], 0xFF)
		if n < 0 {
			break
		}
		for i += n + 1; i < len(data); {
			v := data[i]
			i++
			if v == 0xFF {
				continue
			}
			if v >= markerFirstFrame && v <= markerComment {
				return v, i
			}
			break
		}
	}
	return 0, len(data)
}

// readSegment reads the segment after a marker. The result is true at the end of the picture.
//
// Parameters:
//   - marker: the marker.
func (d *decoder) readSegment(marker byte) (isComplete bool, err error) {
	switch marker {
	case markerStart:
		d.restarts = 0
	case markerEnd:
		return d.endPicture(), nil
	case markerComment:
		return false, d.readComment()
	case markerQuantizer:
		return false, d.readQuantizers()
	case markerRestarts:
		if d.segment.Big16() != 4 {
			return false, picture.Invalid("size of the segment with the restart interval")
		}
		d.restarts = int(d.segment.Big16())
	case markerHuffman:
		err = d.readHuffman()
	case markerFirstFrame, markerFirstFrame + 1, markerFirstFrame + 2, markerLossless, markerLS:
		d.lossless = marker == markerLossless || marker == markerLS
		d.isLS = marker == markerLS
		d.progressive = marker == markerFirstFrame+2
		d.Stream.Profile = avcodec.KnownGrade(int(marker))
		err = d.readHeader()
	case markerParameters:
		err = d.readParameters()
	case markerScan:
		d.scans++
		_ = d.readScan() // As in FFmpeg, the user gets the part of the picture before the error.
	default:
		if marker >= markerJFIF && marker <= markerAPP15 {
			d.readProgramData(marker)
		}
	}
	if err != nil {
		d.isOpen = false
	}
	return false, err
}

// endPicture completes the frame. The result is false if there is no frame, or if it needs a second field.
func (d *decoder) endPicture() bool {
	if d.progressive && d.scans > 0 && d.isOpen {
		d.transformAll()
	}
	d.scans = 0
	if !d.isOpen {
		return false
	}
	return d.endField()
}

// endField goes to the other field. The result is false if the frame needs a second field.
func (d *decoder) endField() bool {
	if !d.isInterlaced {
		return true
	}
	d.isBottom = !d.isBottom
	return d.isBottom == d.bottomIsFirst // Now both fields are in the frame.
}

// readSize reads the size of a segment, and returns the size of its contents.
func (d *decoder) readSize() (int, error) {
	size := int(d.segment.Big16()) - 2
	if size < 0 || size > d.segment.Left() {
		return 0, picture.Invalid("size of the segment")
	}
	return size, nil
}

// readQuantizers reads the tables with the factors of the coefficients.
func (d *decoder) readQuantizers() error {
	size, err := d.readSize()
	if err != nil {
		return err
	}
	for size > 64 {
		head := d.segment.Byte()
		bytes, index := int(head>>4)+1, int(head&15)
		if bytes > 2 || size < 1+64*bytes || index >= len(d.quantizers) {
			return picture.Invalid("table of factors")
		}
		for i := range 64 {
			if bytes == 1 {
				d.quantizers[index][i] = uint16(d.segment.Byte())
			} else {
				d.quantizers[index][i] = d.segment.Big16()
			}
		}
		size -= 1 + 64*bytes
	}
	return nil
}

// huffman is a table of codes. The symbol of an AC code has the number of zeros before the coefficient in the high 4 bits, and
// the number of bits of the coefficient in the low bits.
type huffman struct {
	short [1 << shortBits]shortCode
	codes *bitio.VLC
}

// shortBits is the largest length of a code in the first table.
const shortBits = 9

// shortCode is the result for a code that is not long. The length is zero if the code is long or not correct.
type shortCode struct{ symbol, length uint8 }

// find returns the symbol of the first code in a window, and its number of bits. The symbol is -1 if the code is not correct.
//
// Parameters:
//   - window: refer to [bitio.VLC.Find].
func (h *huffman) find(window uint64) (symbol int32, length int) {
	if e := h.short[window>>(64-shortBits)]; e.length != 0 {
		return int32(e.symbol), int(e.length)
	}
	return h.codes.Find(window)
}

// newHuffman makes a table.
//
// Parameters:
//   - counts: the number of codes for each length. The first number is for the codes with one bit.
//   - symbols: the symbols of the codes, in ascending order of the codes.
func newHuffman(counts, symbols []byte) (*huffman, error) {
	var lengths []int8
	total := 0
	for i, count := range counts {
		lengths = append(lengths, slices.Repeat([]int8{int8(i + 1)}, int(count))...)
		total += int(count) << (len(counts) - 1 - i)
	}
	if total > 1<<len(counts) {
		return nil, picture.Invalid("Huffman table")
	}
	codes, err := bitio.NewVLC(shortBits, bitio.CodesFromLengths(lengths, symbols))
	if err != nil {
		return nil, picture.Invalid("Huffman table")
	}
	h := &huffman{codes: codes}
	for i := range h.short {
		if symbol, length := codes.Find(uint64(i) << (64 - shortBits)); symbol >= 0 && length <= shortBits {
			h.short[i] = shortCode{uint8(symbol), uint8(length)}
		}
	}
	return h, nil
}

// readHuffman reads Huffman tables.
func (d *decoder) readHuffman() error {
	size, err := d.readSize()
	if err != nil {
		return err
	}
	for size > 0 {
		const headSize = 17
		if size < headSize {
			return picture.Invalid("size of the Huffman table")
		}
		head := d.segment.Byte()
		counts := d.segment.Next(headSize - 1)
		total := 0
		for _, count := range counts {
			total += int(count)
		}
		size -= headSize + total
		index := head & 15
		if head>>4 > 1 || int(index) >= len(d.dc) || size < 0 || total > 256 {
			return picture.Invalid("Huffman table")
		}
		table := &d.dc[index]
		if head>>4 == 1 {
			table = &d.ac[index]
		}
		if *table, err = newHuffman(counts, d.segment.Next(total)); err != nil {
			return err
		}
	}
	return nil
}
