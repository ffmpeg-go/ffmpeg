// Decoder for Ut Video
// Copyright (c) 2011 Konstantin Shishkov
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

// Ported to Go from libavcodec/utvideodec.c in FFmpeg 9.1.

// Package utvideo contains the decoder for Ut Video, a lossless video codec.
package utvideo

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	picture.Register(avcodec.Descriptor{Name: "utvideo", LongName: "Ut Video", Options: []string{"threads"}}, openDecoder)
}

// These are the predictions of a sample.
const (
	predictNone = iota
	predictLeft
	predictGradient
	predictMedian
)

// family is a group of formats with the same type of bitstream.
type family int

const (
	familyHuffman family = iota // Huffman codes for 8 bits.
	familyPro                   // Huffman codes for 10 bits.
	familyPacked                // Groups of eight samples that have the same number of bits.
)

// variant has the properties for one codec tag.
type variant struct {
	format avutil.PixelFormat
	family family
	space  avutil.ColorSpace
}

// variants has the properties for all codec tags.
var variants = map[string]variant{
	"ULRG": {avutil.PixelFormatGBRP, familyHuffman, avutil.SpaceUnspecified},
	"ULRA": {avutil.PixelFormatGBRAP, familyHuffman, avutil.SpaceUnspecified},
	"ULY0": {avutil.PixelFormatYUV420P, familyHuffman, avutil.SpaceBT470BG},
	"ULY2": {avutil.PixelFormatYUV422P, familyHuffman, avutil.SpaceBT470BG},
	"ULY4": {avutil.PixelFormatYUV444P, familyHuffman, avutil.SpaceBT470BG},
	"ULH0": {avutil.PixelFormatYUV420P, familyHuffman, avutil.SpaceBT709},
	"ULH2": {avutil.PixelFormatYUV422P, familyHuffman, avutil.SpaceBT709},
	"ULH4": {avutil.PixelFormatYUV444P, familyHuffman, avutil.SpaceBT709},
	"UQY0": {avutil.PixelFormatYUV420P10LE, familyPro, avutil.SpaceUnspecified},
	"UQY2": {avutil.PixelFormatYUV422P10LE, familyPro, avutil.SpaceUnspecified},
	"UQRG": {avutil.PixelFormatGBRP10LE, familyPro, avutil.SpaceUnspecified},
	"UQRA": {avutil.PixelFormatGBRAP10LE, familyPro, avutil.SpaceUnspecified},
	"UMY2": {avutil.PixelFormatYUV422P, familyPacked, avutil.SpaceBT470BG},
	"UMY4": {avutil.PixelFormatYUV444P, familyPacked, avutil.SpaceBT470BG},
	"UMH2": {avutil.PixelFormatYUV422P, familyPacked, avutil.SpaceBT709},
	"UMH4": {avutil.PixelFormatYUV444P, familyPacked, avutil.SpaceBT709},
	"UMRG": {avutil.PixelFormatGBRP, familyPacked, avutil.SpaceUnspecified},
	"UMRA": {avutil.PixelFormatGBRAP, familyPacked, avutil.SpaceUnspecified},
}

// decoder makes pictures from Ut Video packets.
type decoder struct {
	picture.Base
	threads      picture.Threads
	family       family
	isInterlaced bool
	infoSize     uint32 // The number of bytes for the properties of a frame.
	slices       int    // The number of slices of each plane.
	predictor    int
	components   []component
	buffers      [][]byte // Memory for each slice of each plane.
}

// openDecoder makes a decoder.
//
// Parameters: refer to [avcodec.DecoderDescriptor].
func openDecoder(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
	d := &decoder{Base: picture.NewBase(stream), threads: picture.ReadThreads(options)}
	v, ok := variants[d.Tag()]
	if !ok {
		return nil, picture.Invalid("codec tag of Ut Video")
	}
	d.family = v.family
	d.Stream.PixelFormat = v.format
	if v.space != avutil.SpaceUnspecified {
		d.Stream.Color.Space = v.space
	}
	info := v.format.Descriptor()
	if stream.Width <= 0 || stream.Height <= 0 {
		return nil, picture.Invalid("size of the picture")
	}
	if stream.Width&(1<<info.ChromaShiftX-1) != 0 || stream.Height&(1<<info.ChromaShiftY-1) != 0 {
		return nil, picture.Unsupported("size of the picture")
	}

	const proSize, usualSize = 8, 16
	extradata := stream.Extradata
	switch {
	case d.family == familyPro && len(extradata) == proSize:
		d.infoSize = 4
	case d.family == familyPacked && len(extradata) >= usualSize:
		d.slices = int(extradata[9]) + 1
	case d.family == familyHuffman && len(extradata) >= usualSize:
		d.infoSize = binary.LittleEndian.Uint32(extradata[8:])
		flags := binary.LittleEndian.Uint32(extradata[12:])
		d.slices = int(flags>>24) + 1
		d.isInterlaced = flags&0x800 != 0
	default:
		return nil, picture.Invalid("size of the extradata")
	}

	d.components = make([]component, info.Planes())
	for i := range d.components {
		c := &d.components[i]
		*c = component{plane: i, width: stream.Width, height: stream.Height, step: 1, unit: 1}
		if d.isInterlaced {
			c.step, c.unit = 2, 2
		}
		if info.IsYUV() && i > 0 {
			c.width >>= info.ChromaShiftX
			c.height >>= info.ChromaShiftY
		} else if v.format == avutil.PixelFormatYUV420P {
			c.unit *= 2 // A slice of the luma has two rows for each row of the chroma.
		}
	}
	return d, nil
}

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	if err := d.findSlices(packet.Data); err != nil {
		return nil, err
	}
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	f.Interlaced = d.isInterlaced

	count := len(d.components) * d.slices
	if len(d.buffers) < count {
		d.buffers = make([][]byte, count)
	}
	errors := make([]error, count)
	d.threads.Each(count, func(i int) {
		c := &d.components[i/d.slices]
		slice := &d.buffers[i]
		if d.family == familyPro {
			errors[i] = decodeSlice(d, c, c.numbers, f, i%d.slices, slice)
		} else {
			errors[i] = decodeSlice(d, c, c.bytes, f, i%d.slices, slice)
		}
	})
	for _, err := range errors {
		if err != nil {
			f.Release()
			return nil, err
		}
	}
	if !f.PixelFormat.Descriptor().IsYUV() {
		d.restoreRGB(f)
	}
	return f, nil
}

// findSlices reads the properties of a frame, finds the data of its slices and makes the tables for the codes.
//
// Parameters:
//   - data: the data of a packet.
func (d *decoder) findSlices(data []byte) error {
	src := bitio.NewBytes(data)
	if d.family == familyPacked {
		d.predictor = predictGradient
		return d.findPacked(&src)
	}
	isPro := d.family == familyPro
	if isPro {
		info, err := d.readInfo(&src)
		if err != nil {
			return err
		}
		d.slices = int(info>>16&0xff) + 1
	}
	for i := range d.components {
		if err := d.components[i].read(&src, d.slices, isPro); err != nil {
			return err
		}
	}
	if !isPro {
		_, err := d.readInfo(&src)
		return err
	}
	return nil
}

// readInfo reads the properties of a frame, sets the prediction and returns all bits.
//
// Parameters:
//   - src: the remaining data.
func (d *decoder) readInfo(src *bitio.Bytes) (uint32, error) {
	const size = 4
	if src.Left() < size || uint32(src.Left()) < d.infoSize {
		return 0, picture.Invalid("size of a frame")
	}
	info := src.Little32()
	d.predictor = int(info >> 8 & 3)
	return info, nil
}

// findPacked finds the data of the slices for groups of samples.
//
// Parameters:
//   - src: the data of a packet.
func (d *decoder) findPacked(src *bitio.Bytes) error {
	const headerSize = 8
	if src.Byte() != 1 {
		return picture.Invalid("header of a frame")
	}
	src.Skip(3)
	offset := int(src.Little32()) // The position of the table with the sizes.
	if src.Left() <= offset {
		return picture.Invalid("position of the table")
	}
	samples := bitio.NewBytes(src.Rest())
	src.Skip(offset)
	controlSize := int(src.Little32())
	if controlSize > offset {
		return picture.Invalid("size of the groups")
	}
	controls := samples
	controls.Skip(offset - controlSize)
	samples = bitio.NewBytes(samples.Next(offset - controlSize))
	for _, part := range []struct {
		data *bitio.Bytes
		at   func(c *component) *[][]byte
	}{
		{&samples, func(c *component) *[][]byte { return &c.data }},
		{&controls, func(c *component) *[][]byte { return &c.controls }},
	} {
		for i := range d.components {
			slices := part.at(&d.components[i])
			*slices = (*slices)[:0]
			for range d.slices {
				size := int(src.Little32())
				if size > part.data.Left() {
					return picture.Invalid("size of a slice")
				}
				*slices = append(*slices, part.data.Next(size))
			}
		}
	}
	return nil
}
