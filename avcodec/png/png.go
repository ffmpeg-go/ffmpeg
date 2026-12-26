// PNG image format
// Copyright (c) 2003 Fabrice Bellard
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

// Ported to Go from libavcodec/pngdec.c in FFmpeg 9.1.

// Package png decodes PNG files, and the animated APNG files.
package png

import (
	"encoding/binary"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/exif"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/inflate"
)

func init() {
	register := func(name, longName string, animated bool) {
		picture.Register(avcodec.Descriptor{Name: name, LongName: longName},
			func(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
				return &decoder{Base: picture.NewBase(stream), animated: animated}, nil
			})
	}
	register("png", "PNG (Portable Network Graphics) image", false)
	register("apng", "APNG (Animated Portable Network Graphics) image", true)
}

const (
	signature    = "\x89PNG\r\n\x1a\n"
	mngSignature = "\x8aMNG\r\n\x1a\n"
)

// colorType tells which samples a pixel has. It contains the bits usesPalette, hasColor and hasAlpha.
type colorType uint8

const (
	usesPalette colorType = 1 << iota
	hasColor
	hasAlpha

	gray      colorType = 0
	rgb                 = hasColor
	paletted            = hasColor | usesPalette
	grayAlpha           = hasAlpha
	rgbAlpha            = hasColor | hasAlpha
)

// channels returns the number of samples in a pixel.
func (c colorType) channels() int {
	n := 1
	if c&(hasColor|usesPalette) == hasColor {
		n = 3
	}
	if c&hasAlpha != 0 {
		n++
	}
	return n
}

// locoFilter is the filter method of an MNG file in which the red and blue values depend on the green value.
const locoFilter = 64

// header is the information in the chunk IHDR.
type header struct {
	width, height int
	depth         int // The number of bits in a sample.
	color         colorType
	filter        uint8
	interlaced    bool
}

// bits returns the number of bits in a pixel.
func (h *header) bits() int { return h.depth * h.color.channels() }

// decoder decodes one stream.
type decoder struct {
	picture.Base
	header
	animated bool

	hasHeader  bool
	hasPalette bool
	palette    [256]uint32

	hasTransparent bool    // There is a chunk tRNS.
	transparent    [6]byte // The samples of the transparent color. Samples with 16 bits are big-endian.

	colors
	stereo   int // The byte of the chunk sTER, or a negative number if there is no such chunk.
	metadata avutil.Dict
	exif     []byte // The properties from a camera, or nil.

	animation
	reader   rowReader
	started  bool          // There was data of the current image.
	frame    *avutil.Frame // The current picture.
	previous *avutil.Frame // The picture on which the next one can depend, or nil.
}

// Close implements [avcodec.Closer].
func (d *decoder) Close() { d.setPrevious(nil) }

// setPrevious replaces the picture on which the next one can depend.
//
// Parameters:
//   - f: the new picture, or nil. The decoder releases it.
func (d *decoder) setPrevious(f *avutil.Frame) {
	if d.previous != nil {
		d.previous.Release()
	}
	d.previous = f
}

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	d.stereo, d.metadata = -1, avutil.Dict{}
	d.colors.reset()
	d.started, d.frame = false, nil
	data := packet.Data
	switch {
	case !d.animated:
		if len(data) < len(signature) || string(data[:8]) != signature && string(data[:8]) != mngSignature {
			return nil, picture.Invalid("start of the file")
		}
		data = data[len(signature):]
		d.hasHeader, d.hasPalette, d.hasTransparent = false, false, false
	case !d.hasHeader:
		// The extradata has the chunks before the first image.
		if len(d.Stream.Extradata) == 0 {
			return nil, picture.Invalid("size of the extradata")
		}
		if err := d.readChunks(d.Stream.Extradata, false); err != nil {
			return nil, err
		}
	}
	if err := d.readChunks(data, true); err != nil {
		return nil, err
	}
	if !d.started {
		return nil, picture.Invalid("packet without an image")
	}
	if err := d.finish(packet.Key || d.Tag() == "MPNG"); err != nil {
		return nil, err
	}
	return d.frame, nil
}

// readChunks reads the chunks of a packet.
//
// Parameters:
//   - data: the chunks.
//   - image: the data can have an image.
func (d *decoder) readChunks(data []byte, image bool) error {
	control := false // The control chunk of the next image was in this packet.
	for r := bitio.NewBytes(data); r.Left() > 0; {
		size := int(r.Big32())
		if size+8 > r.Left() {
			return picture.Invalid("size of a chunk")
		}
		tag, chunk := string(r.Next(4)), bitio.NewBytes(r.Next(size))
		r.Skip(4) // The checksum.
		switch tag {
		case "IEND":
			if !d.started {
				return picture.Invalid("file without an image")
			}
			return nil
		case "fcTL":
			if !d.animated {
				continue
			}
			if err := d.readControl(&chunk); err != nil {
				return err
			}
			control = true
		case "fdAT", "IDAT":
			if tag == "fdAT" {
				if !d.animated {
					continue
				}
				if !control || chunk.Left() < 4 {
					return picture.Invalid("size of the data of an image")
				}
				chunk.Skip(4) // The number of the chunk.
			}
			if d.animated && !control {
				continue // This image is not a part of the animation.
			}
			if !image {
				return picture.Invalid("extradata with an image")
			}
			if err := d.readData(chunk.Rest()); err != nil {
				return err
			}
		default:
			if err := d.readChunk(tag, &chunk); err != nil {
				return err
			}
		}
	}
	if !d.animated && !(d.started && d.reader.done) {
		return picture.Invalid("size of the file")
	}
	return nil
}

// readChunk reads a chunk that contains no pixels. It ignores unknown chunks.
//
// Parameters:
//   - tag: the name of the chunk.
//   - r: the contents.
func (d *decoder) readChunk(tag string, r *bitio.Bytes) error {
	switch tag {
	case "IHDR":
		return d.readHeader(r)
	case "pHYs":
		if d.started {
			return picture.Invalid("position of the chunk pHYs")
		}
		aspect := avutil.Rational{Num: int(int32(r.Big32())), Den: int(int32(r.Big32()))}
		if aspect.Num < 0 || aspect.Den < 0 {
			aspect = avutil.Rational{Num: 0, Den: 1}
		}
		d.Stream.SampleAspect = aspect
	case "PLTE":
		d.readPalette(r)
	case "tRNS":
		d.readTransparent(r)
	case "tEXt", "zTXt":
		d.readText(r.Rest(), tag == "zTXt")
	case "eXIf":
		if !d.hasHeader {
			return picture.Invalid("position of the chunk eXIf")
		}
		d.exif = slices.Clone(r.Rest())
	case "sTER":
		if mode := r.Byte(); mode <= 1 {
			d.stereo = int(mode)
		}
	case "sBIT":
		return d.readSignificant(r)
	default:
		return d.colors.readChunk(tag, r, &d.metadata)
	}
	return nil
}

// readHeader reads the chunk IHDR.
//
// Parameters:
//   - r: the contents.
func (d *decoder) readHeader(r *bitio.Bytes) error {
	if r.Left() != 13 || d.started || d.hasHeader {
		return picture.Invalid("position or size of the chunk IHDR")
	}
	d.width, d.height = int(int32(r.Big32())), int(int32(r.Big32()))
	if avutil.CheckImageSize(d.width, d.height) != nil {
		d.width, d.height = 0, 0
		return picture.Invalid("size of the picture")
	}
	d.area = area{width: d.width, height: d.height, x: d.area.x, y: d.area.y}
	depth := int(r.Byte())
	if !slices.Contains([]int{1, 2, 4, 8, 16}, depth) {
		return picture.Invalid("number of bits")
	}
	d.depth, d.color = depth, colorType(r.Byte())
	if r.Byte() != 0 {
		return picture.Invalid("compression")
	}
	d.filter, d.interlaced, d.hasHeader = r.Byte(), r.Byte() != 0, true
	return nil
}

// readPalette reads the chunk PLTE. It ignores a chunk with an incorrect size.
//
// Parameters:
//   - r: the contents.
func (d *decoder) readPalette(r *bitio.Bytes) {
	if r.Left()%3 != 0 || r.Left() > 3*len(d.palette) {
		return
	}
	for i := range d.palette {
		d.palette[i] = picture.Opaque
		if r.Left() > 0 {
			d.palette[i] |= r.Big24()
		}
	}
	d.hasPalette = true
}

// readTransparent reads the chunk tRNS. It ignores an incorrect chunk.
//
// Parameters:
//   - r: the contents.
func (d *decoder) readTransparent(r *bitio.Bytes) {
	if !d.hasHeader || d.started {
		return
	}
	size := r.Left()
	switch d.color {
	case paletted:
		if size > len(d.palette) || !d.hasPalette {
			return
		}
		for i := range size {
			d.palette[i] = d.palette[i]&^picture.Opaque | uint32(r.Byte())<<24
		}
	case gray, rgb:
		if size != 2*d.color.channels() || d.depth == 1 {
			return
		}
		for i := range size / 2 {
			sample := r.Big16() & (1<<d.depth - 1)
			if d.depth > 8 {
				binary.BigEndian.PutUint16(d.transparent[2*i:], sample)
			} else {
				d.transparent[i] = byte(sample)
			}
		}
	default:
		return
	}
	d.hasTransparent = true
}

// readSignificant reads the chunk sBIT, which contains the number of bits with information. It ignores an incorrect chunk.
//
// Parameters:
//   - r: the contents.
func (d *decoder) readSignificant(r *bitio.Bytes) error {
	if !d.hasHeader {
		return picture.Invalid("position of the chunk sBIT")
	}
	channels, most := d.color.channels(), d.depth
	if d.color&usesPalette != 0 {
		channels, most = 3, 8
	}
	if d.started || r.Left() < channels {
		return nil
	}
	if bits := int(slices.Max(r.Next(channels))); bits > 0 && bits <= most {
		d.significant = bits
	}
	return nil
}

// expandsTransparent tells if a color becomes an alpha value.
func (d *decoder) expandsTransparent() bool { return d.hasTransparent && d.color != paletted }

// format returns the pixel format of the picture.
func (d *decoder) format() (avutil.PixelFormat, error) {
	formats, alphaFormats := map[colorType]avutil.PixelFormat{}, map[colorType]avutil.PixelFormat{}
	switch {
	case d.color == paletted && d.depth <= 8:
		if d.animated {
			return avutil.PixelFormatRGBA, nil
		}
		return avutil.PixelFormatPAL8, nil
	case d.depth == 1:
		if d.color == gray && !d.animated && !d.hasTransparent {
			return avutil.PixelFormatMONOBLACK, nil
		}
	case d.depth == 16:
		formats = map[colorType]avutil.PixelFormat{
			gray: avutil.PixelFormatGRAY16BE, grayAlpha: avutil.PixelFormatYA16BE,
			rgb: avutil.PixelFormatRGB48BE, rgbAlpha: avutil.PixelFormatRGBA64BE,
		}
		alphaFormats = map[colorType]avutil.PixelFormat{gray: avutil.PixelFormatYA16BE, rgb: avutil.PixelFormatRGBA64BE}
	default:
		formats = map[colorType]avutil.PixelFormat{
			gray: avutil.PixelFormatGRAY8, rgb: avutil.PixelFormatRGB24, rgbAlpha: avutil.PixelFormatRGBA,
		}
		if d.depth == 8 {
			formats[grayAlpha] = avutil.PixelFormatYA8
		}
		alphaFormats = map[colorType]avutil.PixelFormat{gray: avutil.PixelFormatYA8, rgb: avutil.PixelFormatRGBA}
	}
	if d.hasTransparent {
		formats = alphaFormats
	}
	format, found := formats[d.color]
	if !found {
		return 0, picture.Unsupported("type of the pixels")
	}
	return format, nil
}

// startImage prepares the frame and the reader for the first data of an image.
func (d *decoder) startImage() error {
	if !d.hasHeader {
		return picture.Invalid("image without a header")
	}
	err := d.SetSize(d.width, d.height)
	if err != nil {
		return err
	}
	if d.Stream.PixelFormat, err = d.format(); err != nil {
		return err
	}
	if d.color == rgbAlpha || d.color == grayAlpha {
		d.Stream.Color.Alpha = avutil.AlphaStraight
	}
	if d.frame, err = d.NewFrame(); err != nil {
		return err
	}
	d.frame.Key, d.frame.Picture, d.frame.Interlaced = true, avutil.PictureI, d.interlaced
	d.colors.describe(&d.Stream, d.frame, d.hasTransparent)
	if d.code != nil || d.profile != nil || d.standard {
		d.metadata.Delete("gamma") // The other description has priority.
	}
	if d.frame.PixelFormat == avutil.PixelFormatPAL8 {
		copy(picture.Palette(d.frame), d.palette[:])
	}

	r := &d.reader
	r.frame, r.width, r.height, r.top = d.frame, d.area.width, d.area.height, d.area.y
	r.bits, r.depth = d.bits(), d.depth
	r.size, r.left = (r.bits+7)/8, 0
	if !d.packed() {
		r.left = d.area.x * r.size
	}
	r.interlaced, r.loco, r.alpha = d.interlaced, d.filter == locoFilter, d.color == rgbAlpha
	r.y, r.done = 0, false
	r.stream.Reset(inflate.Zlib)
	r.start()
	d.started = true
	return nil
}

// readData reads a part of the pixels.
//
// Parameters:
//   - data: the compressed data.
func (d *decoder) readData(data []byte) error {
	if !d.started {
		if err := d.startImage(); err != nil {
			return err
		}
	}
	return d.reader.add(data)
}

// finish does the operations after the last row.
//
// Parameters:
//   - key: the picture does not depend on the previous one.
func (d *decoder) finish(key bool) error {
	const mostMissing = 95 // The usual value of the option discard_damaged_percentage.
	if d.reader.missing() > mostMissing {
		return picture.Invalid("size of the image")
	}
	f := d.frame
	d.unpack(f)
	if d.exif != nil {
		data := d.exif
		d.exif = nil
		if err := exif.Attach(f, &d.metadata, data, exif.TIFF); err != nil {
			return err
		}
	}
	if d.color == paletted && d.animated {
		d.applyPalette(f)
	}
	if d.expandsTransparent() {
		d.addAlpha(f)
	}
	if p := d.previous; p != nil && !key && p.Width == f.Width && p.Height == f.Height && p.PixelFormat == f.PixelFormat {
		if !d.animated {
			d.addPrevious(f)
		} else if err := d.compose(f); err != nil {
			return err
		}
	}
	if err := d.keepPrevious(f); err != nil {
		return err
	}
	if d.stereo >= 0 {
		stereo := avcodec.NewStereo3D(avcodec.StereoSideBySide)
		stereo.Flags = int32(1 - d.stereo) // The first view is for the right eye if the byte is zero.
		f.SideData = append(f.SideData, avcodec.FrameStereo3D{Stereo3D: stereo})
	}
	f.Metadata.Merge(&d.metadata)
	return nil
}

// unpack makes one byte from each sample that has two or four bits, and from each number of a color. Other pictures do not
// change.
//
// Parameters:
//   - f: the picture.
func (d *decoder) unpack(f *avutil.Frame) {
	bits, scale := d.bits(), byte(1)
	if bits > 4 || bits == 1 && d.color != paletted {
		return
	}
	if d.color != paletted {
		scale = 0xFF / (1<<bits - 1)
	}
	area := area{width: f.Width, height: f.Height}
	if d.packed() {
		area = d.area
	}
	each, mask := 8/bits, byte(1<<bits-1)
	for y := range area.height {
		row := picture.Row(f, 0, area.y+y)
		// The packed samples are at the start of the row, so begin at its end.
		for x := area.width - 1; x >= 0; x-- {
			row[x] = row[x/each] >> (8 - bits - x%each*bits) & mask * scale
		}
		copy(row[area.x:], row[:area.width])
	}
}

// applyPalette replaces the numbers of the colors by the colors. The rows have the numbers at their start.
//
// Parameters:
//   - f: the picture.
func (d *decoder) applyPalette(f *avutil.Frame) {
	for y := range f.Height {
		row := picture.Row(f, 0, y)
		for x := f.Width - 1; x >= 0; x-- {
			color := d.palette[row[x]]
			// The order of the bytes is red, green, blue and alpha.
			binary.BigEndian.PutUint32(row[4*x:], color<<8|color>>24)
		}
	}
}

// addAlpha adds an alpha value to each pixel. It is zero for the transparent color.
//
// Parameters:
//   - f: the picture. The rows have the pixels without an alpha value at their start.
func (d *decoder) addAlpha(f *avutil.Frame) {
	size, alphaSize := d.reader.size, 1
	if d.depth > 8 {
		alphaSize = 2
	}
	transparent := string(d.transparent[:size])
	for y := range f.Height {
		row := picture.Row(f, 0, y)
		for x := f.Width - 1; x >= 0; x-- {
			pixel := row[x*(size+alphaSize):][:size+alphaSize]
			copy(pixel, row[x*size:][:size])
			alpha := byte(0xFF)
			if string(pixel[:size]) == transparent {
				alpha = 0
			}
			for i := size; i < len(pixel); i++ {
				pixel[i] = alpha
			}
		}
	}
}

// addPrevious adds the bytes of the previous picture. Only video files with PNG pictures use this.
//
// Parameters:
//   - f: the picture.
func (d *decoder) addPrevious(f *avutil.Frame) {
	sizes, _ := avutil.ImageLinesizes(f.PixelFormat, f.Width)
	size := d.reader.size
	if d.expandsTransparent() {
		size += (d.depth + 7) / 8
	}
	size = min(sizes[0], f.Width*size)
	for y := range f.Height {
		row := picture.Row(f, 0, y)[:size]
		addBytes(row, row, picture.Row(d.previous, 0, y))
	}
}
