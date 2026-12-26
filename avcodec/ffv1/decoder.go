// Decoder for FFV1 video
// Copyright (c) 2003-2013 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/ffv1dec.c in FFmpeg 9.1.

// Package ffv1 contains the decoder for FFV1, a lossless video codec.
package ffv1

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avcodec/rangecoder"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	picture.Register(avcodec.Descriptor{Name: "ffv1", LongName: "FFmpeg video codec #1", Options: []string{"threads"}}, openDecoder)
}

// decoder makes pictures from FFV1 packets.
type decoder struct {
	picture.Base
	header
	threads   picture.Threads
	depthHint int // The number of bits of a sample in the properties of the stream.
	slices    []slice
	current   []slice       // The slices of the last frame.
	previous  *avutil.Frame // It is nil if there is none.
	hasKey    bool          // The decoder had a correct key frame.
	// wasDamaged tells for each slice if a frame since the last key frame has damaged data.
	wasDamaged []bool
}

// openDecoder makes a decoder.
//
// Parameters: refer to [avcodec.DecoderDescriptor].
func openDecoder(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
	d := &decoder{Base: picture.NewBase(stream), threads: picture.ReadThreads(options), depthHint: stream.BitsPerRawSample}
	if stream.Width <= 0 || stream.Height <= 0 {
		return nil, picture.Invalid("size of the picture")
	}
	d.columns, d.rows = 1, 1
	if len(stream.Extradata) > 0 {
		if err := d.readExtradata(stream.Extradata, stream.Width, stream.Height); err != nil {
			return nil, err
		}
	}
	d.slices = make([]slice, d.columns*d.rows)
	for i := range d.slices {
		s := &d.slices[i]
		s.header = &d.header
		s.width, s.height = stream.Width, stream.Height
	}
	return d, nil
}

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	previous := d.previous
	d.previous = nil
	if previous != nil {
		defer previous.Release()
	}
	r := rangecoder.NewDecoder(packet.Data)
	isKey, err := d.readHeader(r, len(packet.Data))
	if err != nil {
		return nil, err
	}
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	f.Key, f.Picture = isKey, avutil.PictureI
	if order := d.Stream.FieldOrder; d.major() < 3 && order > avcodec.FieldProgressive {
		f.Interlaced = true
		f.TopFieldFirst = order == avcodec.FieldTopTop || order == avcodec.FieldTopBottom
	}
	d.previous = f.Share()
	if err := d.findSlices(r, packet.Data); err != nil {
		f.Release()
		return nil, err
	}
	d.threads.Each(len(d.current), func(i int) { d.current[i].decode(f) })
	for i := range d.current {
		s := &d.current[i]
		if s.setFrame(f, d.Stream.SampleAspect); s.isDamaged && previous != nil {
			s.copyFrom(previous, f)
			d.wasDamaged[i] = true
		}
	}
	return f, nil
}

// readHeader reads the header of a frame.
//
// Parameters:
//   - r: the bitstream.
//   - size: the number of bytes of the frame.
func (d *decoder) readHeader(r *rangecoder.Decoder, size int) (isKey bool, err error) {
	state := uint8(rangecoder.Middle)
	if isKey = r.Bit(&state); isKey {
		d.hasKey = false
		if err := d.readKeyHeader(r); err != nil {
			return false, err
		}
		d.hasKey = true
	} else if !d.hasKey {
		return false, picture.Invalid("frame without a key frame")
	}

	// These are the smallest possible sizes.
	width, height := d.Stream.Width, d.Stream.Height
	if d.coder != coderRice {
		if size < width*height/(128*8) {
			return false, picture.Invalid("size of a frame")
		}
		return isKey, nil
	}
	slices := 1 + width>>23
	width /= slices
	runs := 0
	for ; width > 1<<runBits[runs]; runs++ {
		width -= int(runBits[runs])
	}
	if size < (height+runs+6)/8*slices {
		return false, picture.Invalid("size of a frame")
	}
	return isKey, nil
}

// readKeyHeader reads the properties in a key frame.
//
// Parameters:
//   - r: the bitstream.
func (d *decoder) readKeyHeader(r *rangecoder.Decoder) error {
	states := rangecoder.NewStates()
	if d.major() < 2 {
		if err := d.readFrameHeader(r, &states, d.depthHint); err != nil {
			return err
		}
	}
	format := d.format()
	if format == avutil.PixelNone {
		return picture.Unsupported("this pixel format")
	}
	if d.colors == colorBayer && d.version <= minor(4, 2) {
		return picture.Invalid("version for sensor data")
	}
	d.Stream.PixelFormat, d.Stream.BitsPerRawSample = format, d.depth

	count := len(d.slices)
	switch d.major() {
	case 0, 1:
		if err := d.tables[0].read(r); err != nil {
			return err
		}
	case 2:
		count = int(r.Number(&states, false))
	default:
		count = d.countSlices(r.Data())
	}
	if count < 1 || count > len(d.slices) {
		return picture.Invalid("number of slices")
	}
	d.current, d.wasDamaged = d.slices[:count], make([]bool, count)
	for i := range d.current {
		s := &d.current[i]
		s.planes = [mostPlanes]planeState{}
		switch d.major() {
		case 0, 1:
			for p := range d.contextPlanes() {
				s.planes[p].setTable(0, d.tables[0].count)
			}
		case 2:
			if err := s.readPosition(r, &states, d.Stream.Width, d.Stream.Height); err != nil {
				return err
			}
			if err := s.readTables(r, &states); err != nil {
				return err
			}
		}
	}
	return nil
}

// sliceSize returns the size of the last slice in the data, with its trailer. The size is at the start of the trailer.
//
// Parameters:
//   - data: the slices. There must be sufficient bytes for the trailer.
func (h *header) sliceSize(data []byte) int {
	size := data[len(data)-h.trailerSize():]
	return int(size[0])<<16 | int(size[1])<<8 | int(size[2]) + h.trailerSize()
}

// countSlices returns the number of slices in a frame since version 3.
//
// Parameters:
//   - data: the frame.
func (h *header) countSlices(data []byte) int {
	const most = 1024
	count := 0
	for ; count < most && len(data) > h.trailerSize(); count++ {
		size := h.sliceSize(data)
		if size > len(data) {
			break
		}
		data = data[:len(data)-size]
	}
	return count
}

// findSlices finds the data of each slice.
//
// Parameters:
//   - r: the bitstream of the first slice, which starts after the header of the frame.
//   - data: the frame.
func (d *decoder) findSlices(r *rangecoder.Decoder, data []byte) error {
	for i := len(d.current) - 1; i >= 0; i-- {
		size := len(data)
		if i > 0 || d.major() > 2 {
			if len(data) < d.trailerSize() {
				return picture.Invalid("size of a slice")
			}
			if size = d.sliceSize(data); size > len(data) {
				return picture.Invalid("size of a slice")
			}
		}
		start := len(data) - size
		if i == 0 {
			start = 0
		}
		s, part := &d.current[i], data[start:][:size]
		data = data[:start]
		if s.coder = r; i == 0 {
			r.SetData(part)
		} else {
			s.coder = rangecoder.NewDecoder(part)
		}
		s.isDamaged = d.wasDamaged[i] || d.hasChecksum && !isCorrect(part, d.firstChecksum)
	}
	return nil
}

// copyFrom copies the samples of a different frame to the area of the slice.
//
// Parameters:
//   - src: the different frame.
//   - dst: the frame that gets the samples.
func (s *slice) copyFrom(src, dst *avutil.Frame) {
	descriptor := dst.PixelFormat.Descriptor()
	steps := descriptor.PixelSteps()
	for i := range descriptor.Planes() {
		x, y, width, height := s.x, s.y, s.width, s.height
		if i == 1 || i == 2 {
			x, y = x>>s.shiftX, y>>s.shiftY
			width, height = -(-width >> s.shiftX), -(-height >> s.shiftY)
		}
		if descriptor.Component[i].Depth > 8 {
			x *= 2 // For some formats, this is not the correct column. FFmpeg does the same.
		}
		for row := range height {
			copy(picture.Row(dst, i, y+row)[x:][:width*steps[i]], picture.Row(src, i, y+row)[x:])
		}
	}
}
