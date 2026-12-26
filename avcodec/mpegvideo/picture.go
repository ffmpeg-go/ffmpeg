// Pictures of the decoder of MPEG-1 and MPEG-2 video
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2013 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg12dec.c, libavcodec/mpegvideo_dec.c and libavcodec/mpegpicture.c in FFmpeg 9.1.

package mpegvideo

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// blockSize is the width and the height of a macroblock in luma pixels.
const blockSize = 16

// layout has the format of the pictures in a sequence.
type layout struct {
	width, height  int
	columns, rows  int // The size in macroblocks.
	pixels         avutil.PixelFormat
	shiftX, shiftY int // The chroma planes are smaller than the luma plane by these powers of two.
	progressive    bool
}

// newLayout finds the format of the pictures from the headers.
//
// Parameters:
//   - s: the sequence.
func newLayout(s *sequence) layout {
	l := layout{
		width: s.width, height: s.height, columns: (s.width + 15) / 16, rows: (s.height + 15) / 16, pixels: s.format(),
		progressive: s.progressive,
	}
	if s.isMPEG2 && !s.progressive {
		l.rows = (s.height + 31) / 32 * 2 // Each field has complete macroblocks.
	}
	if s.chroma < 3 {
		l.shiftX = 1
	}
	if s.chroma < 2 {
		l.shiftY = 1
	}
	return l
}

// planeShifts returns the powers of two by which a plane is smaller than the luma plane.
//
// Parameters:
//   - plane: the number of the plane.
func (l *layout) planeShifts(plane int) (x, y int) {
	if plane == 0 {
		return 0, 0
	}
	return l.shiftX, l.shiftY
}

// picture is a frame that the decoder makes or uses for predictions.
type picture struct {
	frame   avutil.Frame
	buffer  *avutil.Buffer
	planes  [3][]byte
	strides [3]int
	dummy   bool // It replaces a picture that the stream does not have.
	discard bool // The user does not want this picture.
}

// allocate gives the picture new memory.
//
// Parameters:
//   - l: the format.
//   - clears: set all pixels to zero. If not, the contents are not defined.
func (p *picture) allocate(l *layout, clears bool) {
	const (
		alignment = 32
		margin    = 32 // The functions that move blocks can read some bytes after the last pixel.
	)
	var sizes [3]int
	total := 0
	for plane := range sizes {
		x, y := l.planeShifts(plane)
		p.strides[plane] = (blockSize*l.columns>>x + alignment - 1) &^ (alignment - 1)
		sizes[plane] = p.strides[plane]*(blockSize*l.rows>>y) + margin
		total += sizes[plane]
	}
	p.buffer.Release()
	p.buffer = avutil.NewBuffer(total)
	p.dummy, p.discard = false, false
	p.frame = avutil.Frame{PixelFormat: l.pixels, Width: l.width, Height: l.height}
	for plane, rest := 0, p.buffer.Data; plane < len(sizes); plane++ {
		p.planes[plane], rest = rest[:sizes[plane]:sizes[plane]], rest[sizes[plane]:]
		p.frame.Linesize[plane] = p.strides[plane]
	}
	p.frame.Data = p.planes[:]
	if clears {
		clear(p.buffer.Data)
	}
}

// fill gives all pixels the same value.
//
// Parameters:
//   - value: the value.
func (p *picture) fill(value byte) {
	for _, plane := range p.planes {
		for i := range plane {
			plane[i] = value
		}
	}
}

// newPicture returns a picture with new memory. It uses an old picture again if the decoder does not need it.
func (d *decoder) newPicture() *picture {
	// A stream can have only one field of a picture. Also, the repair does not make all chroma pixels if the chroma planes have
	// as many rows as the luma plane. FFmpeg shows parts of old pictures then.
	clears := d.coding.structure != avcodec.StructureFrame || d.layout.shiftY == 0
	for _, p := range d.pictures {
		if p != d.current && p != d.last && p != d.next {
			p.allocate(&d.layout, clears)
			return p
		}
	}
	p := &picture{}
	p.allocate(&d.layout, clears)
	d.pictures = append(d.pictures, p)
	return p
}

// dropPictures releases all pictures.
func (d *decoder) dropPictures() {
	for _, p := range d.pictures {
		p.buffer.Release()
	}
	d.pictures, d.current, d.last, d.next = nil, nil, nil, nil
}

// addDummies adds the pictures to which the current picture refers if they are not in the stream.
func (d *decoder) addDummies() {
	const gray = 0x80
	if d.last == nil && d.coding.kind != avutil.PictureI {
		d.last = d.newPicture()
		d.last.dummy = true
		d.last.fill(gray)
	}
	if d.next == nil && d.coding.kind == avutil.PictureB {
		d.next = d.newPicture()
		d.next.dummy = true
		d.next.fill(0)
	}
}

// startPicture prepares for the first slice of a frame or of a field.
//
// Parameters:
//   - packet: the packet that contains the picture.
//   - size: the size of the data with the picture.
func (d *decoder) startPicture(packet *avcodec.Packet, size int) error {
	// A macroblock has at least two or three bits. If there is much less data, do not use time for the picture.
	if d.layout.columns*d.layout.rows*11/(33*2*8) > size {
		return invalid("size of a picture")
	}
	c := &d.coding
	if !d.isFirstField && c.structure != avcodec.StructureFrame {
		if d.current == nil {
			return invalid("second field without a first field")
		}
		d.addDummies()
		return nil
	}

	d.current = nil
	p := d.newPicture()
	d.current = p
	p.discard = packet.Discard
	f := &p.frame
	f.PTS, f.Duration, f.Picture, f.Key = packet.PTS, packet.Duration, c.kind, c.kind == avutil.PictureI
	f.Source = packet.Source()
	f.SampleAspect, f.Color = d.parameters.SampleAspect, d.parameters.Color
	f.Interlaced = !c.progressive && !d.sequence.progressive
	f.TopFieldFirst = c.topFieldFirst || c.structure == avcodec.StructureTopField
	f.ExtraFields = c.extraFields(d.sequence.progressive)
	f.SideData = d.user.take(d.pan)

	if c.kind != avutil.PictureB {
		d.last, d.next = d.next, p
	}
	d.addDummies()
	if c.structure == avcodec.StructureFrame {
		d.status.Start(d.layout.columns, d.layout.rows)
		d.isRepaired = false
	}
	return nil
}

// take returns the information for a new picture. The next picture does not get it again.
//
// Parameters:
//   - pan: the part of the picture that a device must show.
func (u *userData) take(pan avcodec.FramePanScan) avutil.FrameDataList {
	list := avutil.FrameDataList{pan}
	if len(u.captions) > 0 {
		list = append(list, avcodec.FrameCaptions{Data: string(u.captions)})
	}
	if u.isStereo {
		list = append(list, avcodec.FrameStereo3D{Stereo3D: avcodec.NewStereo3D(u.stereo)})
	}
	if u.active >= 0 {
		list = append(list, avcodec.FrameActiveFormat{Format: uint8(u.active)})
	}
	u.captions, u.isStereo, u.active = u.captions[:0], false, -1
	return list
}

// show gives a picture to the user.
//
// Parameters:
//   - p: the picture.
//   - time: the decoding time of the packet that completed the output of the picture.
//   - emit: refer to [avcodec.Decoder].
func (d *decoder) show(p *picture, time int64, emit func(*avutil.Frame) error) error {
	if p.discard {
		return nil
	}
	f := p.frame
	f.PTS = d.times.Guess(f.PTS, time)
	f.SetBuffer(p.buffer)
	defer f.Release()
	return emit(&f)
}
