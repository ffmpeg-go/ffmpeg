// Lagarith lossless decoder
// Copyright (c) 2009 Nathan Caldwell <saintdev (at) gmail.com>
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

// Ported to Go from libavcodec/lagarith.c in FFmpeg 9.1.

// Package lagarith contains the decoder for Lagarith, a lossless codec for video in RGB, YUY2 or YV12.
package lagarith

import (
	"encoding/binary"
	"fmt"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{Name: "lagarith", LongName: "Lagarith lossless", Type: avcodec.Video, ID: avcodec.Lagarith},
		New:        newDecoder,
	})
}

// These are the types of frames. The first byte of a packet has the type.
const (
	frameUnalignedRGB = 2 // RGB with a width that is not a multiple of 4.
	frameYUY2         = 3
	frameRGB          = 4
	frameSolidGray    = 5 // All bytes have the same value.
	frameSolidColor   = 6
	frameRGBA         = 8
	frameSolidRGBA    = 9
	frameYV12         = 10
)

// These are the indexes of the planes in the pixel formats gbrp and gbrap.
const (
	planeGreen = iota
	planeBlue
	planeRed
	planeAlpha
)

// source tells where the data of a plane is.
type source struct {
	plane int // The index of the plane in the frame.
	field int // The position of the offset in the packet. If it is zero, the plane is the first one after the offsets.
}

// These are the planes of a frame, in the order in which the decoder reads them.
var (
	sourcesYUY2 = []source{{0, 0}, {1, 1}, {2, 5}}
	sourcesYV12 = []source{{0, 0}, {2, 1}, {1, 5}}
	sourcesRGB  = []source{{planeRed, 5}, {planeGreen, 1}, {planeBlue, 0}}
	sourcesRGBA = append(sourcesRGB[:len(sourcesRGB):len(sourcesRGB)], source{planeAlpha, 9})
)

// decoder makes one frame from each packet.
type decoder struct {
	parameters avcodec.Parameters
	frame      avutil.Frame
	zeros      int // The number of zeros that the last plane did not use. It is more than zero only for damaged data.
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream. The number of bits for each sample tells if a gray picture has an alpha plane.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	return &decoder{parameters: *stream}, nil
}

// Parameters returns the format of the frames. The pixel format is known after the first packet.
func (d *decoder) Parameters() *avcodec.Parameters { return &d.parameters }

// Decode makes a frame from one packet.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil || len(packet.Data) == 0 {
		return nil // The original encoder makes an empty packet if the picture does not change.
	}
	f := &d.frame
	defer f.Release()
	f.PTS, f.Duration, f.Source = packet.PTS, packet.Duration, packet.Source()
	f.Key, f.Picture = true, avutil.PictureI
	if err := d.decode(packet.Data); err != nil {
		return err
	}
	return emit(f)
}

// decode makes the planes of the frame.
//
// Parameters:
//   - data: the packet.
func (d *decoder) decode(data []byte) error {
	solid := avutil.PixelFormatGBRAP
	if d.parameters.BitsPerCodedSample == 24 {
		solid = avutil.PixelFormatGBRP
	}
	var color [4]byte // Blue, green, red and alpha.
	copy(color[:], data[1:])
	switch kind := data[0]; kind {
	case frameSolidGray:
		return d.fill(solid, color[0], color[0], color[0], color[0])
	case frameSolidColor:
		return d.fill(solid, color[1], color[0], color[2], 0xFF)
	case frameSolidRGBA:
		return d.fill(avutil.PixelFormatGBRAP, color[1], color[0], color[2], color[3])
	case frameRGB, frameUnalignedRGB:
		return d.decodeRGB(avutil.PixelFormatGBRP, sourcesRGB, data)
	case frameRGBA:
		return d.decodeRGB(avutil.PixelFormatGBRAP, sourcesRGBA, data)
	case frameYUY2:
		return d.decodePlanes(avutil.PixelFormatYUV422P, sourcesYUY2, data)
	case frameYV12:
		return d.decodePlanes(avutil.PixelFormatYUV420P, sourcesYV12, data)
	default:
		return fmt.Errorf("Lagarith frame of type %d: %w", kind, avutil.ErrUnsupported)
	}
}

// allocate gives the frame new memory.
//
// Parameters:
//   - format: the pixel format of the picture. It can be different for each picture.
func (d *decoder) allocate(format avutil.PixelFormat) error {
	d.parameters.PixelFormat = format
	f := &d.frame
	f.PixelFormat, f.Width, f.Height = format, d.parameters.Width, d.parameters.Height
	return f.AllocateImage()
}

// fill makes a picture with one color.
//
// Parameters:
//   - format: the pixel format.
//   - values: the value for each plane.
func (d *decoder) fill(format avutil.PixelFormat, values ...byte) error {
	if err := d.allocate(format); err != nil {
		return err
	}
	for i, plane := range d.frame.Data {
		for at := range plane {
			plane[at] = values[i]
		}
	}
	return nil
}

// decodeRGB makes a picture with the planes of an RGB format. The planes for red and blue have the differences from green.
//
// Parameters: refer to [decoder.decodePlanes].
func (d *decoder) decodeRGB(format avutil.PixelFormat, sources []source, data []byte) error {
	if err := d.decodePlanes(format, sources, data); err != nil {
		return err
	}
	f := &d.frame
	for y := range f.Height {
		row := func(plane int) []byte { return f.Data[plane][y*f.Linesize[plane]:][:f.Width] }
		green, blue, red := row(planeGreen), row(planeBlue), row(planeRed)
		for x, g := range green {
			blue[x] += g
			red[x] += g
		}
	}
	return nil
}

// decodePlanes decodes all planes of a picture at the same time.
//
// Parameters:
//   - format: the pixel format.
//   - sources: the positions of the planes.
//   - data: the packet.
func (d *decoder) decodePlanes(format avutil.PixelFormat, sources []source, data []byte) error {
	if err := d.allocate(format); err != nil {
		return err
	}
	header := make([]byte, 13)
	copy(header, data)
	first := 9
	if len(sources) == 4 {
		first = 13
	}
	f, descriptor := &d.frame, format.Descriptor()
	planes := make([]plane, len(sources))
	for i, s := range sources {
		offset := first
		if s.field != 0 {
			offset = int(binary.LittleEndian.Uint32(header[s.field:]))
		}
		if offset >= len(data) {
			return fmt.Errorf("position of a plane: %w", avutil.ErrInvalidData)
		}
		width, isRGB := f.Width, descriptor.Flags&avutil.PixelRGB != 0
		if !isRGB && s.plane != 0 {
			width = (width + 1) / 2
		}
		planes[i] = plane{
			format: format, isRGB: isRGB, isLuma: width == f.Width, source: data[offset:],
			pixels: f.Data[s.plane], stride: f.Linesize[s.plane], width: width, height: descriptor.PlaneHeight(s.plane, f.Height),
		}
	}

	var threads sync.WaitGroup
	for i := range planes[1:] {
		threads.Go(planes[1+i].decode)
	}
	planes[0].decode()
	threads.Wait()
	for i := range planes {
		p := &planes[i]
		if d.zeros != 0 { // The data is damaged. FFmpeg starts the plane with the zeros of the plane before.
			p.zeros = d.zeros
			p.decode()
		}
		if d.zeros = p.zeros; p.err != nil {
			return p.err
		}
	}
	return nil
}
