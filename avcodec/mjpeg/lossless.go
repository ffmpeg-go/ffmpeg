// Lossless JPEG encoder
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2003 Alex Beregszaszi
// Copyright (c) 2003-2004 Michael Niedermayer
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

// Ported to Go from libavcodec/ljpegenc.c in FFmpeg 9.1.

package mjpeg

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "ljpeg", LongName: "Lossless JPEG", ID: avcodec.LJPEG, Type: avcodec.Video, Options: []string{"pred", "strict", "flags", "bitexact"},
		},
		VideoSupport: avcodec.VideoSupport{
			PixelFormats: []avutil.PixelFormat{
				avutil.PixelFormatBGR24, avutil.PixelFormatBGRA, avutil.PixelFormatBGR0, avutil.PixelFormatYUVJ420P, avutil.PixelFormatYUVJ444P,
				avutil.PixelFormatYUVJ422P, avutil.PixelFormatYUV420P, avutil.PixelFormatYUV444P, avutil.PixelFormatYUV422P,
			},
			Ranges: []avutil.ColorRange{avutil.RangeLimited, avutil.RangeFull},
		},
		New: newLosslessEncoder,
	})
}

// prediction is the method to predict a pixel from the pixels near it.
type prediction byte

// These are the values of [prediction] that the encoder supports.
const (
	predictLeft prediction = iota + 1
	predictAbove
	predictCorner
)

// choose returns the prediction.
//
// Parameters:
//   - left, above, corner: the pixels at the left, above, and above at the left.
func (p prediction) choose(left, above, corner int) int {
	switch p {
	case predictLeft:
		return left
	case predictAbove:
		return above
	}
	return corner
}

// losslessEncoder is the encoder for lossless JPEG.
type losslessEncoder struct {
	parameters avcodec.Parameters
	picture    Picture
	prediction prediction
	components []componentSize
	pixels     bitio.Writer
	output     bitio.Writer
	row        [][4]int  // The last row of a picture with the colors red, green and blue, after the color transform.
	planes     [3][]byte // Copies of the planes with more pixels at the edges, if the size is not a multiple of the group.
}

// newLosslessEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - o: the options.
func newLosslessEncoder(frames *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) {
	e := &losslessEncoder{parameters: *frames, components: componentSizes(frames), row: make([][4]int, frames.Width+1)}
	e.prediction = prediction(o.NamedInt("pred", int(predictLeft), int(predictLeft), int(predictCorner), map[string]int{
		"left": int(predictLeft), "plane": int(predictAbove), "median": int(predictCorner),
	}))
	p := &e.parameters
	p.ID, p.Type, p.TimeBase, p.Device, p.Pool = avcodec.LJPEG, avcodec.Video, avutil.Rational{}, nil, nil
	isExact := avcodec.ReadFlags(o).Has(avcodec.FlagBitExact)
	e.picture = Picture{Format: p, BitExact: o.Bool("bitexact", false) || isExact, Tables: &Usual, Prediction: byte(e.prediction)}
	return e, CheckFormat(frames, o.Compliance())
}

// Parameters implements [avcodec.Encoder].
func (e *losslessEncoder) Parameters() *avcodec.Parameters { return &e.parameters }

// Encode implements [avcodec.Encoder].
func (e *losslessEncoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame == nil {
		return nil
	}
	e.picture.SideData = frame.SideData
	header, err := e.picture.AppendHeader(e.output.Bytes()[:0])
	if err != nil {
		return err
	}
	e.output, e.pixels = bitio.NewWriter(header), bitio.NewWriter(e.pixels.Bytes())
	e.output.Append(header)
	if e.parameters.PixelFormat.Descriptor().Flags&avutil.PixelRGB != 0 {
		e.writeColors(frame)
	} else {
		e.writePlanes(frame)
	}
	AppendEscaped(&e.output, &e.pixels, 0)
	e.output.Append(EndOfPicture)
	data := e.output.Bytes()

	p := &avcodec.Packet{PTS: frame.PTS, DTS: frame.PTS, Duration: frame.Duration, Key: true}
	p.Allocate(len(data))
	copy(p.Data, data)
	defer p.Release()
	return emit(p)
}

// writeColors writes the pixels of a picture with the colors red, green and blue. A transform changes them to one brightness
// and two differences.
//
// Parameters:
//   - frame: the picture.
func (e *losslessEncoder) writeColors(frame *avutil.Frame) {
	const middle, mask = 1 << 8, 1<<9 - 1
	count, step := len(e.components), 4
	if frame.PixelFormat == avutil.PixelFormatBGR24 {
		step = 3
	}
	for i := range e.row[0] {
		e.row[0][i] = middle
	}
	for y := range frame.Height {
		source, method := frame.Data[0][y*frame.Linesize[0]:][:step*frame.Width], e.prediction
		if y == 0 {
			method = predictLeft
		}
		left := e.row[0]
		above, corner := left, left
		for x := range frame.Width {
			blue, green, red := int(source[0]), int(source[1]), int(source[2])
			pixel := [4]int{(blue + 2*green + red) >> 2, blue - green + middle, red - green + middle}
			if count == 4 {
				pixel[3] = int(source[3])
			}
			source = source[step:]
			for i := range count {
				difference := (pixel[i]-method.choose(left[i], above[i], corner[i])+middle)&mask - middle
				Usual.Means[(i+1)>>1&1].Write(&e.pixels, NewCoefficient(0, difference))
			}
			corner, above, left = above, e.row[x+1], pixel
			e.row[x] = pixel
		}
	}
}

// writePlanes writes the pixels of a picture with one luma plane and two chroma planes.
//
// Parameters:
//   - frame: the picture.
func (e *losslessEncoder) writePlanes(frame *avutil.Frame) {
	group := e.components[0]
	columns, rows := (frame.Width+group.columns-1)/group.columns, (frame.Height+group.rows-1)/group.rows
	var planes [3][]byte
	var strides [3]int
	for i, size := range e.components {
		planes[i], strides[i] = e.complete(frame, i, columns*size.columns, rows*size.rows)
	}
	for y := range rows {
		for x := range columns {
			for i, size := range e.components {
				codes := Usual.Means[(i+1)>>1]
				for row := y * size.rows; row < (y+1)*size.rows; row++ {
					for column := x * size.columns; column < (x+1)*size.columns; column++ {
						at := row*strides[i] + column
						value := int(planes[i][at]) - e.predict(planes[i], strides[i], column, row)
						codes.Write(&e.pixels, NewCoefficient(0, value))
					}
				}
			}
		}
	}
}

// predict returns the prediction of a pixel.
//
// Parameters:
//   - pixels, stride: the plane.
//   - x, y: the position of the pixel.
func (e *losslessEncoder) predict(pixels []byte, stride, x, y int) int {
	at := y*stride + x
	switch {
	case x == 0 && y == 0:
		return 128
	case y == 0:
		return int(pixels[at-1])
	case x == 0:
		return int(pixels[at-stride])
	}
	return e.prediction.choose(int(pixels[at-1]), int(pixels[at-stride]), int(pixels[at-stride-1]))
}

// complete returns a plane that has all pixels of the last groups. The new pixels repeat the pixels at the edge. FFmpeg reads
// the memory after the plane, and thus its output depends on the source of the frame.
//
// Parameters:
//   - frame: the picture.
//   - i: the number of the plane.
//   - columns, rows: the size that is necessary.
//
// It returns the pixels and the distance between two rows.
func (e *losslessEncoder) complete(frame *avutil.Frame, i, columns, rows int) ([]byte, int) {
	source, stride := frame.Data[i], frame.Linesize[i]
	width, height := frame.Width, frame.Height
	if d := frame.PixelFormat.Descriptor(); i > 0 {
		width, height = -(-width >> d.ChromaShiftX), -(-height >> d.ChromaShiftY)
	}
	if columns == width && rows == height {
		return source, stride
	}
	if e.planes[i] == nil {
		e.planes[i] = make([]byte, columns*rows)
	}
	for y := range rows {
		row := e.planes[i][y*columns:][:columns]
		copy(row, source[min(y, height-1)*stride:][:width])
		for x := width; x < columns; x++ {
			row[x] = row[width-1]
		}
	}
	return e.planes[i], columns
}
