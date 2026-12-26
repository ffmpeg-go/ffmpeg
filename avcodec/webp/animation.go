// This file decodes animated WebP pictures.
// Copyright (c) 2013 Aneesh Dogra <aneesh@sugarlabs.org>
// Copyright (c) 2013 Justin Ruggles <justin.ruggles@gmail.com>
// Copyright (c) 2020 Pexeso Inc.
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

// Ported to Go from libavcodec/webp.c in FFmpeg 9.1.

package webp

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// area is a rectangle of the canvas.
type area struct{ x, y, width, height int }

// animation reads animated pictures. A packet has a small picture that changes a part of the canvas.
type animation struct {
	picture.Kept // The canvas.
	contents     contents
	background   [4]byte // The alpha, red, green and blue values.
	last         area    // The part of the previous packet.
	clearsLast   bool    // The part of the previous packet becomes empty before the next change.
}

// newAnimation makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options of the decoder.
func newAnimation(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
	a := &animation{Kept: picture.NewKept(stream), contents: newContents(stream, options)}
	if color := stream.Extradata; len(color) >= 4 {
		a.background = [4]byte{color[3], color[2], color[1], color[0]}
	}
	return a, nil
}

// Close implements [avcodec.Closer].
func (a *animation) Close() {
	a.Kept.Close()
	a.contents.Close()
}

// NextPicture implements [picture.Follower]. A packet has only one picture, but this picture sets its duration.
func (a *animation) NextPicture() *avutil.Frame { return nil }

// ReadPicture implements [picture.Reader].
func (a *animation) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const (
		flagClears    = 1
		flagOverwrite = 2
	)
	r := bitio.NewBytes(packet.Data)
	x, y := 2*int(r.Little24()), 2*int(r.Little24())
	r.Skip(6) // The size is also in the picture.
	duration, flags := int64(r.Little24()), r.Byte()
	overwrites := flags&flagOverwrite != 0

	var f *avutil.Frame
	a.contents.alpha = nil
	for {
		part, found, err := nextChunk(&r)
		if err == nil && found {
			if part.tag == "ALPH" {
				err = a.contents.readAlpha(part.data)
			} else if f == nil {
				f, err = a.contents.readPicture(part)
				if f != nil {
					defer f.Release()
					all := area{0, 0, a.Stream.Width, a.Stream.Height}
					err = a.prepare(f, packet.Key || overwrites && area{x, y, f.Width, f.Height} == all)
				}
			}
		}
		if err != nil {
			return nil, err
		}
		if !found {
			break
		}
	}
	if f == nil {
		return nil, picture.Invalid("packet without pixels")
	}
	if x+f.Width > a.Stream.Width || y+f.Height > a.Stream.Height {
		return nil, picture.Invalid("position of the picture")
	}
	canvas, err := a.Previous()
	if err != nil {
		return nil, err
	}
	if canvas.PixelFormat == avutil.PixelFormatARGB {
		drawRGB(canvas, f, x, y, !overwrites)
	} else {
		drawYUV(canvas, f, x, y, !overwrites && f.PixelFormat == canvas.PixelFormat)
	}
	a.last, a.clearsLast = area{x, y, f.Width, f.Height}, flags&flagClears != 0

	out, err := a.Show()
	out.Picture, out.Duration = avutil.PictureP, duration
	if packet.Key {
		out.Picture = avutil.PictureI
	}
	// The canvas can be older than the first picture with known color properties.
	color := a.Stream.Color
	color.Override(out.Color)
	out.Color = color
	return out, err
}

// prepare makes the canvas ready for a new picture.
//
// Parameters:
//   - f: the picture.
//   - isNew: the canvas does not keep the earlier pictures.
func (a *animation) prepare(f *avutil.Frame, isNew bool) error {
	format := avutil.PixelFormatYUVA420P
	if f.PixelFormat == avutil.PixelFormatARGB {
		format = f.PixelFormat
	}
	a.Stream.Color = a.contents.Stream.Color
	if isNew {
		a.Kept.Close()
	}
	if a.IsEmpty() {
		a.Stream.PixelFormat = format
		canvas, err := a.Previous()
		if err != nil {
			return err
		}
		a.fill(canvas, area{0, 0, canvas.Width, canvas.Height})
		return nil
	}
	canvas, err := a.Previous()
	if err != nil {
		return err
	}
	if format == avutil.PixelFormatARGB && canvas.PixelFormat != format {
		// After a picture without a loss, the canvas has the format of this picture. It does not change again.
		old := canvas.Share()
		defer old.Release()
		a.Stream.PixelFormat = format
		if canvas, err = a.Previous(); err != nil {
			return err
		}
		drawRGB(canvas, old, 0, 0, false)
	}
	if a.clearsLast {
		a.fill(canvas, a.last)
	}
	return nil
}

// fill fills a part of the canvas with the background.
//
// Parameters:
//   - canvas: the canvas.
//   - part: the part.
func (a *animation) fill(canvas *avutil.Frame, part area) {
	if canvas.PixelFormat == avutil.PixelFormatARGB {
		for y := range part.height {
			picture.Repeat(picture.Row(canvas, 0, part.y+y)[4*part.x:][:4*part.width], a.background[:])
		}
		return
	}
	alpha, red, green, blue := int(a.background[0]), int(a.background[1]), int(a.background[2]), int(a.background[3])
	values := [4]int{
		(263*red + 516*green + 100*blue + fixedHalf + 16<<fixedBits) >> fixedBits,
		(-152*red-298*green+450*blue+fixedHalf-1)>>fixedBits + 128,
		(450*red-377*green-73*blue+fixedHalf-1)>>fixedBits + 128,
		alpha,
	}
	for plane, value := range values {
		p := part.of(plane)
		for y := range p.height {
			row := picture.Row(canvas, plane, p.y+y)[p.x:][:p.width]
			for i := range row {
				row[i] = byte(value)
			}
		}
	}
}

// of returns the same part of a plane of a frame with the format yuva420p.
//
// Parameters:
//   - plane: the number of the plane.
func (a area) of(plane int) area {
	if plane == 1 || plane == 2 {
		return area{a.x / 2, a.y / 2, (a.width + 1) / 2, (a.height + 1) / 2}
	}
	return a
}

// These are the unit of the factors for the conversion of colors, and its half.
const (
	fixedBits = 10
	fixedHalf = 1 << (fixedBits - 1)
)

// blend mixes two values.
type blend struct{ above, below, scale uint32 }

// newBlend returns the factors for a pixel above another pixel, and the alpha value of the result.
//
// Parameters:
//   - above, below: the alpha values. The first one is not zero.
func newBlend(above, below uint8) (b blend, alpha uint8) {
	b.above, b.below = uint32(above), uint32(below)*(256-uint32(above))>>8
	sum := b.above + b.below
	b.scale = 1 << 24 / sum
	return b, uint8(sum)
}

// mix changes a value.
//
// Parameters:
//   - below: the value of the lower pixel, which the function replaces.
//   - above: the value of the upper pixel.
func (b blend) mix(below *uint8, above uint8) {
	*below = uint8((uint32(above)*b.above + uint32(*below)*b.below) * b.scale >> 24)
}

// drawRGB puts a picture on a canvas with the format argb.
//
// Parameters:
//   - canvas: the canvas.
//   - f: the picture, with any format.
//   - x, y: the position of the picture.
//   - blends: the picture is above the canvas. Otherwise, it replaces the pixels.
func drawRGB(canvas, f *avutil.Frame, x, y int, blends bool) {
	row := make([]byte, 4*f.Width)
	for line := range f.Height {
		if f.PixelFormat == avutil.PixelFormatARGB {
			row = picture.Row(f, 0, line)[:4*f.Width]
		} else {
			convertRow(row, f, line)
		}
		dst := picture.Row(canvas, 0, y+line)[4*x:][:len(row)]
		if !blends || f.PixelFormat == avutil.PixelFormatYUV420P {
			copy(dst, row)
			continue
		}
		for i := 0; i < len(row); i += 4 {
			above, below := row[i:][:4], dst[i:][:4]
			switch above[0] {
			case 0:
			case 255:
				copy(below, above)
			default:
				b, alpha := newBlend(above[0], below[0])
				below[0] = alpha
				for j := 1; j < 4; j++ {
					b.mix(&below[j], above[j])
				}
			}
		}
	}
}

// convertRow converts a row to the format argb.
//
// Parameters:
//   - dst: gets the pixels.
//   - f: the frame. Its format is yuv420p or yuva420p.
//   - y: the number of the row.
func convertRow(dst []byte, f *avutil.Frame, y int) {
	luma, u, v := picture.Row(f, 0, y), picture.Row(f, 1, y/2), picture.Row(f, 2, y/2)
	var alpha []byte
	if f.PixelFormat == avutil.PixelFormatYUVA420P {
		alpha = picture.Row(f, 3, y)
	}
	for x := range len(dst) / 4 {
		cb, cr := int(u[x/2])-128, int(v[x/2])-128
		value := (int(luma[x])-16)*1192 + fixedHalf
		pixel := uint32(0xFF)
		if alpha != nil {
			pixel = uint32(alpha[x])
		}
		pixel |= uint32(pixels.ClipUint8((value+1634*cr)>>fixedBits))<<redShift |
			uint32(pixels.ClipUint8((value-401*cb-832*cr)>>fixedBits))<<greenShift |
			uint32(pixels.ClipUint8((value+2066*cb)>>fixedBits))<<blueShift
		binary.LittleEndian.PutUint32(dst[4*x:], pixel)
	}
}

// drawYUV puts a picture on a canvas with the format yuva420p.
//
// Parameters:
//   - canvas: the canvas.
//   - f: the picture. Its format is yuv420p or yuva420p.
//   - x, y: the position of the picture. The numbers are even.
//   - blends: the picture is above the canvas, and it has an alpha plane. Otherwise, it replaces the pixels.
func drawYUV(canvas, f *avutil.Frame, x, y int, blends bool) {
	part := area{x, y, f.Width, f.Height}
	if blends {
		blendChroma(canvas, f, part) // This is first, because it uses the alpha plane of the canvas.
		blendLuma(canvas, f, part)
		return
	}
	for plane := range canvas.Data {
		p := part.of(plane)
		for line := range p.height {
			dst := picture.Row(canvas, plane, p.y+line)[p.x:][:p.width]
			if plane < len(f.Data) {
				copy(dst, picture.Row(f, plane, line))
				continue
			}
			for i := range dst {
				dst[i] = 255
			}
		}
	}
}

// blendLuma changes the luma plane and the alpha plane of the canvas. Refer to [drawYUV].
//
// Parameters:
//   - canvas, f: the canvas and the picture.
//   - part: the position of the picture.
func blendLuma(canvas, f *avutil.Frame, part area) {
	for y := range part.height {
		luma, alpha := picture.Row(f, 0, y), picture.Row(f, 3, y)
		dst := picture.Row(canvas, 0, part.y+y)[part.x:][:part.width]
		below := picture.Row(canvas, 3, part.y+y)[part.x:][:part.width]
		for x := range dst {
			switch alpha[x] {
			case 0:
			case 255:
				dst[x], below[x] = luma[x], 255
			default:
				var b blend
				b, below[x] = newBlend(alpha[x], below[x])
				b.mix(&dst[x], luma[x])
			}
		}
	}
}

// blendChroma changes the chroma planes of the canvas. A chroma value uses the mean alpha value of its pixels.
//
// Parameters: refer to [blendLuma].
func blendChroma(canvas, f *avutil.Frame, part area) {
	small := part.of(1)
	for y := range small.height {
		rows := min(part.height-2*y, 2)
		for x := range small.width {
			columns := min(part.width-2*x, 2)
			above, below := 0, 0
			for i := range rows {
				source, dst := picture.Row(f, 3, 2*y+i)[2*x:], picture.Row(canvas, 3, part.y+2*y+i)[part.x+2*x:]
				for j := range columns {
					above += int(source[j])
					below += int(dst[j])
				}
			}
			count := rows * columns
			above, below = (above+count-1)/count, (below+count-1)/count
			if above == 0 {
				continue
			}
			b, _ := newBlend(uint8(above), uint8(below))
			for plane := 1; plane <= 2; plane++ {
				value := picture.Row(f, plane, y)[x]
				dst := &picture.Row(canvas, plane, small.y+y)[small.x+x]
				if above == 255 {
					*dst = value
				} else {
					b.mix(dst, value)
				}
			}
		}
	}
}
