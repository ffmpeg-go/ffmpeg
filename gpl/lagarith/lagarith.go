// Lagarith lossless encoder
// Copyright (c) 2011 Ben Greenwood
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from compression.cpp and prediction.cpp in Lagarith 1.3.27.

// Package lagarith contains the encoder for Lagarith, a lossless codec for video in RGB, YUY2 or YV12. FFmpeg has only the
// decoder.
package lagarith

import (
	"encoding/binary"
	"fmt"
	"slices"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	formats := make([]avutil.PixelFormat, len(layouts))
	for i := range layouts {
		formats[i] = layouts[i].format
	}
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "lagarith", LongName: "Lagarith lossless", Type: avcodec.Video, ID: avcodec.Lagarith,
		},
		VideoSupport: avcodec.VideoSupport{PixelFormats: formats},
		New:          newEncoder,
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

// layout tells how the encoder stores the pictures of a pixel format.
type layout struct {
	format  avutil.PixelFormat
	kind    byte // The type of the frame.
	bits    int  // The number of bits of a pixel in the original format.
	planes  []int
	predict predictor
	columns int // The width must be a multiple of this number.
	rows    int // The height must be a multiple of this number.
}

// layouts contains the pixel formats, with the best one first.
var layouts = []layout{
	{avutil.PixelFormatGBRP, frameRGB, 24, []int{planeBlue, planeGreen, planeRed}, predictRGB, 1, 1},
	{avutil.PixelFormatGBRAP, frameRGBA, 32, []int{planeBlue, planeGreen, planeRed, planeAlpha}, predictRGB, 1, 1},
	{avutil.PixelFormatYUV420P, frameYV12, 12, []int{0, 2, 1}, predictYV12, 4, 2},
	{avutil.PixelFormatYUV422P, frameYUY2, 16, []int{0, 1, 2}, predictYUY2, 4, 1},
}

// encoder makes one packet from each frame.
type encoder struct {
	layout
	parameters avcodec.Parameters
	workers    []worker // There is one for each plane, in the order of the packet.
}

// worker encodes one plane of each picture. It keeps the memory for the next picture.
type worker struct {
	source, values []byte // The pixels without padding, and their differences from the prediction.
	coder          planeCoder
	data           []byte // The result.
}

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
func newEncoder(frames *avcodec.Parameters, _ *avutil.Options) (avcodec.Encoder, error) {
	i := slices.IndexFunc(layouts, func(l layout) bool { return l.format == frames.PixelFormat })
	if i < 0 {
		return nil, fmt.Errorf("Lagarith with the pixel format %s: %w", frames.PixelFormat, avutil.ErrUnsupported)
	}
	e := &encoder{layout: layouts[i], parameters: *frames}
	if frames.Width%e.columns != 0 || frames.Height%e.rows != 0 {
		return nil, fmt.Errorf("Lagarith with the size %dx%d: the width must be a multiple of %d, and the height a multiple of %d: %w",
			frames.Width, frames.Height, e.columns, e.rows, avutil.ErrUnsupported)
	}
	e.workers = make([]worker, len(e.planes))
	e.parameters.ID = avcodec.Lagarith
	e.parameters.BitsPerCodedSample = e.bits
	e.parameters.Extradata = make([]byte, 4) // The original encoder writes the number of its conversion here. Zero is for no conversion.
	return e, nil
}

// Parameters returns the format of the stream.
func (e *encoder) Parameters() *avcodec.Parameters { return &e.parameters }

// Encode makes a packet from one frame.
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame == nil {
		return nil
	}
	if frame.Width != e.parameters.Width || frame.Height != e.parameters.Height || frame.PixelFormat != e.format {
		return fmt.Errorf("change of the frame format: %w", avutil.ErrUnsupported)
	}
	var threads sync.WaitGroup
	for i := range e.workers {
		threads.Go(func() { e.encodePlane(frame, i) })
	}
	threads.Wait()

	head := make([]byte, 1+4*(len(e.workers)-1)) // The type, and the position of each plane after the first one.
	size := len(head)
	for i := range e.workers {
		if i > 0 {
			binary.LittleEndian.PutUint32(head[4*i-3:], uint32(size))
		}
		size += len(e.workers[i].data)
	}
	if head[0] = e.kind; e.kind == frameRGB && frame.Width%4 != 0 {
		head[0] = frameUnalignedRGB
	}
	var packet avcodec.Packet
	defer packet.Release()
	if color := e.solidColor(); color != nil {
		packet.Allocate(len(color))
		copy(packet.Data, color)
	} else {
		packet.Allocate(size)
		rest := packet.Data[copy(packet.Data, head):]
		for i := range e.workers {
			rest = rest[copy(rest, e.workers[i].data):]
		}
	}
	packet.SetTimes(frame)
	return emit(&packet)
}

// encodePlane encodes one plane of a frame.
//
// Parameters:
//   - frame: the frame.
//   - index: the index of the plane in the packet.
func (e *encoder) encodePlane(frame *avutil.Frame, index int) {
	w, plane := &e.workers[index], e.planes[index]
	descriptor := e.format.Descriptor()
	width, height := frame.Width, descriptor.PlaneHeight(plane, frame.Height)
	row := func(plane, y int) []byte { return frame.Data[plane][y*frame.Linesize[plane]:][:width] }
	if descriptor.Flags&avutil.PixelRGB == 0 {
		if plane != 0 {
			width /= 2
		}
		w.source = slices.Grow(w.source[:0], width*height)
		for y := range height {
			w.source = append(w.source, row(plane, y)...)
		}
	} else {
		w.source = slices.Grow(w.source[:0], width*height)
		for y := range height { // The bottom row is first.
			w.source = append(w.source, row(plane, height-1-y)...)
			if plane == planeBlue || plane == planeRed {
				added := w.source[y*width:]
				for x, green := range row(planeGreen, height-1-y) {
					added[x] -= green
				}
			}
		}
	}
	w.values = slices.Grow(w.values[:0], width*height)[:width*height]
	e.predict(w.values, w.source, width, plane == 0)
	w.data = w.coder.append(w.data[:0], w.values)
}

// solidColor returns the packet for an RGB picture with only one color, or nil for all other pictures.
func (e *encoder) solidColor() []byte {
	if e.kind != frameRGB && e.kind != frameRGBA {
		return nil
	}
	var color [4]byte // Blue, green, red and alpha.
	for i := range e.workers {
		if e.workers[i].data[0] != planeSolid {
			return nil
		}
		color[i] = e.workers[i].source[0]
	}
	green := color[1]
	color[0] += green
	color[2] += green
	switch {
	case e.kind == frameRGBA:
		return append([]byte{frameSolidRGBA}, color[:]...)
	case color[0] == green && color[2] == green:
		return []byte{frameSolidGray, green}
	}
	return append([]byte{frameSolidColor}, color[:3]...)
}
