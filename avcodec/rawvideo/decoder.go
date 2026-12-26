// Decoder for raw video
// Copyright (c) 2001 Fabrice Bellard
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

// Ported to Go from libavcodec/rawdec.c in FFmpeg 9.1.

// Package rawvideo contains the decoder and the encoder for video without compression.
package rawvideo

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// paletteSize is the number of bytes in a palette.
const paletteSize = 1024

// decoder makes frames that use the memory of the packets, if the packets have the layout of a frame.
type decoder struct {
	codec
	tag       string // The code of the pixel format in the file, or four zero bytes.
	shifted   int    // The number of bits in each 16-bit value, if this is less than 16.
	depth     int    // The number of bits for one pixel of a monochrome format or a format with a palette.
	expand    bool   // The rows have padding or pixels of less than 8 bits.
	flip      bool   // The first row is the bottom row.
	topField  int    // The value of the option: -1 if the user did not set it.
	frame     avutil.Frame
	palette   [paletteSize]byte
	alignment int // The rows can have padding to a multiple of this number of bytes.
}

// zeroTag is the code of a stream that has no code.
const zeroTag = "\x00\x00\x00\x00"

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream. If the pixel format is not known, the code or the number of bits gives it.
//   - options: the option "top".
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	p := *stream
	d := &decoder{tag: string(binary.LittleEndian.AppendUint32(nil, p.Tag)), alignment: 4}
	d.topField = options.Int("top", -1, -1, 1)
	switch {
	case d.tag == "raw " || d.tag == "NO16":
		p.PixelFormat = MOVFormat(p.BitsPerCodedSample)
	case d.tag == "WRAW":
		p.PixelFormat = AVIFormat(p.BitsPerCodedSample)
	case d.tag != zeroTag && !d.hasBitTag():
		p.PixelFormat = Format(p.Tag)
	case p.PixelFormat == avutil.PixelNone && p.BitsPerCodedSample != 0:
		p.PixelFormat = AVIFormat(p.BitsPerCodedSample)
	}
	var err error
	if d.codec, err = newCodec(&p); err != nil {
		return nil, err
	}
	d.flip = bytes.HasSuffix(p.Extradata, []byte("BottomUp\x00")) ||
		slices.Contains([]string{"cyuv", "\x03\x00\x00\x00", "WRAW"}, d.tag)
	d.chooseLayout()
	if p.PixelFormat == avutil.PixelFormatPAL8 && p.BitsPerCodedSample == 1 {
		copy(d.palette[:], "\xff\xff\xff\xff")
	}
	return d, nil
}

// hasBitTag tells if the code is "BIT" and the size of the words. Then the values can be packed without padding bits.
func (d *decoder) hasBitTag() bool { return d.tag[:3] == "BIT" }

// chooseLayout finds how the packets differ from a frame.
func (d *decoder) chooseLayout() {
	p := &d.parameters
	bits := p.BitsPerCodedSample
	mono := p.PixelFormat == avutil.PixelFormatMONOBLACK || p.PixelFormat == avutil.PixelFormatMONOWHITE
	paletted := p.PixelFormat == avutil.PixelFormatPAL8
	nut := d.tag == "B1W0" || d.tag == "B0W1" || d.tag == "PAL\x08"
	if d.depth = bits; mono {
		d.depth = 1
	} else if bits == 0 {
		d.depth = 8
	}
	known := bits == 1 || bits == 2 || bits == 4 || bits == 8 || bits == 0 && (mono || d.tag == "PAL\x08")
	if known && (mono || paletted) && (d.tag == zeroTag || d.tag == "raw " || nut) {
		d.expand, d.alignment = true, 16
	} else if p.PixelFormat.Descriptor().BitsPerPixel() == 16 && bits > 8 && bits < 16 {
		d.shifted = bits
	}
}

// Decode makes a frame from one packet.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	p := &d.parameters
	paletted := p.PixelFormat == avutil.PixelFormatPAL8
	stride := len(packet.Data) / p.Height
	switch d.tag {
	case "B1W0", "B0W1":
		stride = (p.Width + 7) / 8
	case "PAL\x08":
		stride = p.Width
	}
	if stride == 0 || len(packet.Data) < stride*p.Height || d.expand && stride < (p.Width*d.depth+7)/8 {
		return fmt.Errorf("packet too small (%d): %w", len(packet.Data), avutil.ErrInvalidData)
	}
	image, buffer, err := d.image(packet, stride)
	if err != nil {
		return err
	}
	defer buffer.Release()
	if d.tag == "AV1x" || d.tag == "AVup" {
		image = image[max(len(image)-d.frameSize, 0):] // The image is at the end.
	}
	want := d.frameSize
	if paletted {
		want -= paletteSize // The palette is optional.
		d.readPalette(packet)
	}
	if len(image) < want {
		return fmt.Errorf("packet has %d bytes, but a frame needs %d: %w", len(image), want, avutil.ErrInvalidData)
	}
	f := &d.frame
	defer f.Release()
	f.PixelFormat, f.Width, f.Height = p.PixelFormat, p.Width, p.Height
	f.PTS, f.Duration = packet.PTS, packet.Duration
	f.Key, f.Picture = true, avutil.PictureI
	f.Interlaced = d.topField >= 0 || p.FieldOrder > avcodec.FieldProgressive
	f.TopFieldFirst = d.topField == 1 || p.FieldOrder == avcodec.FieldTopTop || p.FieldOrder == avcodec.FieldTopBottom
	if err := f.SetImage(image); err != nil {
		return err
	}
	if paletted && len(image) < d.frameSize {
		f.Data[1] = bytes.Clone(d.palette[:])
	}
	f.SetBuffer(buffer)
	d.movePlanes(f, image)
	if err := d.changePixels(f); err != nil {
		return err
	}
	return emit(f)
}

// image returns the bytes of the packet in the layout of a frame, and the memory that has them. The caller must release
// the memory.
//
// Parameters:
//   - packet: the packet.
//   - stride: the number of bytes from one row in the packet to the next.
func (d *decoder) image(packet *avcodec.Packet, stride int) ([]byte, *avutil.Buffer, error) {
	data := packet.Data
	switch {
	case d.expand:
		size := d.frameSize
		if d.parameters.PixelFormat == avutil.PixelFormatPAL8 {
			size -= paletteSize
		}
		buffer := avutil.NewBuffer(size)
		row := size / d.parameters.Height
		for y := range d.parameters.Height {
			d.expandRow(buffer.Data[y*row:][:row], data[y*stride:])
		}
		return buffer.Data[:size], buffer, nil
	case d.shifted != 0:
		buffer := avutil.NewBuffer(max(d.frameSize, len(data)))
		clear(buffer.Data)
		return buffer.Data, buffer, d.widen(buffer.Data, data)
	case packet.Buffer() == nil:
		buffer := avutil.NewBuffer(len(data))
		copy(buffer.Data, data)
		return buffer.Data, buffer, nil
	}
	return data, packet.Buffer().Retain(), nil
}

// expandRow makes one byte from each pixel of a row. The rows of a monochrome picture do not change.
//
// Parameters:
//   - dst: the pixels.
//   - src: the packed pixels.
func (d *decoder) expandRow(dst, src []byte) {
	bits := d.depth
	if bits == 8 || d.parameters.PixelFormat != avutil.PixelFormatPAL8 {
		copy(dst, src)
		return
	}
	mask := byte(1<<bits - 1)
	for x := range dst {
		position := x * bits
		dst[x] = src[position>>3] >> (8 - bits - position&7) & mask
	}
}

// widen changes values of less than 16 bits to 16 bits.
//
// Parameters:
//   - dst: the result.
//   - src: the values. Each one has two bytes, but with a code that starts with "BIT", there are no padding bits.
func (d *decoder) widen(dst, src []byte) error {
	var order binary.ByteOrder = binary.LittleEndian
	if d.parameters.PixelFormat.Descriptor().Flags&avutil.PixelBigEndian != 0 {
		order = binary.BigEndian
	}
	bits := d.shifted
	scale := func(v uint32) uint16 { return uint16(v<<(16-bits) | v>>(2*bits-16)) }
	if !d.hasBitTag() {
		for i := 0; i+1 < len(src); i += 2 {
			order.PutUint16(dst[i:], scale(uint32(order.Uint16(src[i:]))))
		}
		return nil
	}
	// The last character of the code is the number of bits in each little-endian word, or zero.
	word := int(d.tag[3]) / 8
	if word != 0 && word != 2 && word != 4 {
		return fmt.Errorf("word size of %d bits: %w", d.tag[3], avutil.ErrInvalidData)
	}
	if word != 0 {
		src = bytes.Clone(src)
		for w := range slices.Chunk(src[:len(src)/word*word], word) {
			slices.Reverse(w)
		}
	}
	r := bitio.NewReader(src)
	for i := range d.parameters.Width * d.parameters.Height {
		order.PutUint16(dst[2*i:], scale(r.Bits(bits)))
	}
	return nil
}

// readPalette keeps the palette that comes with a packet.
//
// Parameters:
//   - packet: the packet.
func (d *decoder) readPalette(packet *avcodec.Packet) {
	if side := packet.SideData.Get(avcodec.SidePalette); len(side) == paletteSize {
		copy(d.palette[:], side)
	} else if d.tag == "PAL\x08" {
		if rest := packet.Data[d.parameters.Width*d.parameters.Height:]; len(rest) <= paletteSize {
			copy(d.palette[:], rest)
		}
	}
}

// alignedRows are the formats with one plane whose rows can have padding.
var alignedRows = []avutil.PixelFormat{
	avutil.PixelFormatRGB24, avutil.PixelFormatBGR24, avutil.PixelFormatGRAY8, avutil.PixelFormatRGB555LE,
	avutil.PixelFormatRGB555BE, avutil.PixelFormatRGB565LE, avutil.PixelFormatMONOWHITE,
	avutil.PixelFormatMONOBLACK, avutil.PixelFormatPAL8,
}

// movePlanes corrects the start and the row size of the planes for files that have padding or a different order.
//
// Parameters:
//   - f: the frame.
//   - image: the bytes of the image.
func (d *decoder) movePlanes(f *avutil.Frame, image []byte) {
	align := func(size int) int { return (size + d.alignment - 1) / d.alignment * d.alignment }
	if row := align(f.Linesize[0]); !d.expand && slices.Contains(alignedRows, f.PixelFormat) && row*f.Height <= len(image) {
		f.Linesize[0], f.Data[0] = row, image[:row*f.Height]
	}
	if d.tag == "NV12" {
		first, second := align(f.Linesize[0]), align(f.Linesize[1])
		luma, chroma := first*f.Height, second*((f.Height+1)/2)
		if luma+chroma <= len(image) {
			f.Linesize[0], f.Linesize[1] = first, second
			f.Data[0], f.Data[1] = image[:luma], image[luma:luma+chroma]
		}
	}
	switch d.tag {
	case "YV12", "YV16", "YV24", "YVU9":
		f.Data[1], f.Data[2] = f.Data[2], f.Data[1]
	case "I420":
		// Some files have one more row and one more column than the header tells.
		large := (f.Width + 1) * (f.Height + 1)
		if f.Width&1 == 0 && f.Height&1 == 0 && large*3/2 == len(image) {
			size := len(f.Data[1])
			f.Data[1] = image[large:][:size]
			start := large + size + (large-f.Width*f.Height)/4
			f.Data[2] = image[start:][:size]
		}
	}
}

// changePixels makes the changes that need new memory for the pixels.
//
// Parameters:
//   - f: the frame.
func (d *decoder) changePixels(f *avutil.Frame) error {
	signed, rotated := d.tag == "yuv2", d.tag == "b64a"
	if !d.flip && !signed && !rotated {
		return nil
	}
	if err := f.MakeWritable(); err != nil {
		return err
	}
	pixels, stride := f.Data[0], f.Linesize[0]
	if d.flip { // Only the first plane changes.
		row := make([]byte, stride)
		for top, bottom := 0, f.Height-1; top < bottom; top, bottom = top+1, bottom-1 {
			a, b := pixels[top*stride:][:stride], pixels[bottom*stride:][:stride]
			copy(row, a)
			copy(a, b)
			copy(b, row)
		}
	}
	for y := range f.Height {
		row := pixels[y*stride:]
		switch {
		case signed: // The chroma values have a sign.
			for x := range f.Width {
				row[2*x+1] ^= 0x80
			}
		case rotated: // The alpha value is before the colors.
			for x := range f.Width {
				v := binary.BigEndian.Uint64(row[8*x:])
				binary.BigEndian.PutUint64(row[8*x:], v<<16|v>>48)
			}
		}
	}
	return nil
}
