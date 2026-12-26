// Sorenson Video 1 decoder
// Copyright (c) 2002 The Xine project
// Copyright (c) 2002 The FFmpeg project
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

// Ported to Go from libavcodec/svq1dec.c in FFmpeg 9.1.

// Package svq1 decodes Sorenson Video 1. QuickTime files used this codec before Sorenson Video 3.
package svq1

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// macroblockSize is the number of rows and columns of a macroblock in all planes.
const macroblockSize = 16

func init() {
	picture.Register(avcodec.Descriptor{
		Name: "svq1", LongName: "Sorenson Vector Quantizer 1 / Sorenson Video 1 / SVQ1",
	}, open)
}

// decoder decodes a stream. A macroblock is a prediction from the previous picture plus vectors from codebooks.
type decoder struct {
	picture.Base
	*tables
	r        bitio.Reader
	previous *avutil.Frame
	vectors  []point // The motion vectors near the current macroblock. Refer to [decoder.predictors].
	number   uint32  // The number of the last picture.
	isWrong  bool    // The encoder of the picture exchanged two of the means.
}

// open makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func open(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	d := &decoder{Base: picture.NewBase(stream), tables: newTables(), number: 0xff}
	d.Stream.PixelFormat = avutil.PixelFormatYUV410P
	d.Stream.Width, d.Stream.Height = (stream.Width+3)&^3, (stream.Height+3)&^3
	return d, nil
}

// Close releases the previous picture.
func (d *decoder) Close() {
	if d.previous != nil {
		d.previous.Release()
		d.previous = nil
	}
}

// align returns a length that is a multiple of the size of a macroblock.
//
// Parameters:
//   - length: the length.
func align(length int) int { return (length + macroblockSize - 1) &^ (macroblockSize - 1) }

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	code, err := d.unlock(packet.Data)
	if err != nil {
		return nil, err
	}
	h, err := d.readHeader(code)
	if err != nil {
		return nil, err
	}
	if err := d.SetSize(h.width, h.height); err != nil {
		return nil, err
	}
	if d.r.Left() < align(h.width)*align(h.height)/(macroblockSize*macroblockSize) {
		return nil, picture.Invalid("size of the packet")
	}
	f, err := d.NewBlockFrame(h.width, h.height)
	if err != nil {
		return nil, err
	}
	if h.isIntra {
		f.Key, f.Picture = true, avutil.PictureI
	} else {
		f.Key, f.Picture = false, avutil.PictureP
	}
	for i := range f.Data {
		width, height := align(h.width), align(h.height)
		if i > 0 {
			width, height = align(h.width/4), align(h.height/4)
		}
		if h.isIntra {
			err = d.readIntraPlane(f, i, width, height)
		} else {
			err = d.readInterPlane(f, i, width, height)
		}
		if err != nil {
			f.Release()
			return nil, err
		}
	}
	if !h.isDroppable {
		d.Close()
		d.previous = f.Share()
	}
	return f, nil
}

// unlock starts to read a packet and returns its first code. In some packets the first bytes have a simple encryption.
//
// Parameters:
//   - data: the data of the packet.
func (d *decoder) unlock(data []byte) (code uint32, err error) {
	const (
		codeSize = 22
		unlocked = 0x20 // The code of a packet without the encryption.
		start    = 4    // The position of the first byte with the encryption.
		words    = 4
	)
	d.r = bitio.NewReader(data)
	code = d.r.Bits(codeSize)
	if code&^0x70 != 0 || code&0x60 == 0 {
		return 0, picture.Invalid("start code")
	}
	if code == unlocked {
		return code, nil
	}
	if len(data) < start+8*words {
		return 0, picture.Invalid("size of the packet")
	}
	data = append([]byte(nil), data...)
	for i := range words {
		word, key := data[start+4*i:][:4], data[start+4*(2*words-1-i):][:4]
		word[0], word[1], word[2], word[3] = word[2]^key[0], word[3]^key[1], word[0]^key[2], word[1]^key[3]
	}
	d.r = bitio.NewReader(data)
	d.r.Skip(codeSize)
	return code, nil
}

// header is the header of a picture.
type header struct {
	width, height int
	isIntra       bool // The picture has no reference.
	isDroppable   bool // The picture is not a reference.
}

// sizes has the usual sizes of a picture. The next number shows that the size is in the header.
var sizes = [7][2]int{{160, 120}, {128, 96}, {176, 144}, {352, 288}, {704, 576}, {240, 180}, {320, 240}}

// readHeader reads the header of a picture.
//
// Parameters:
//   - code: the first code of the packet.
func (d *decoder) readHeader(code uint32) (h header, err error) {
	r := &d.r
	h.width, h.height = d.Stream.Width, d.Stream.Height
	number := r.Bits(8)
	d.isWrong = number == 0 && d.number == 0 && len(d.Stream.Extradata) == 0
	d.number = number
	switch r.Bits(2) {
	case 0:
		h.isIntra = true
	case 1:
	case 2:
		h.isDroppable = true
	default:
		return h, picture.Invalid("type of the picture")
	}
	if h.isIntra {
		if code == 0x50 || code == 0x60 {
			r.Skip(16) // The checksum.
		}
		if code^0x10 >= 0x50 {
			r.Skip(8 * int(r.Bits(8))) // A text.
		}
		r.Skip(5)
		if i := int(r.Bits(3)); i < len(sizes) {
			h.width, h.height = sizes[i][0], sizes[i][1]
		} else {
			h.width, h.height = int(r.Bits(12)), int(r.Bits(12))
		}
		if h.width == 0 || h.height == 0 {
			return h, picture.Invalid("size of the picture")
		}
	}
	if r.Flag() {
		r.Skip(2) // The packet and the components have checksums.
		if r.Bits(2) != 0 {
			return h, picture.Invalid("header")
		}
	}
	if r.Flag() {
		r.Skip(8)
		for r.Left() > 0 && r.Flag() {
			r.Skip(8)
		}
	}
	if r.Left() <= 0 {
		return h, picture.Invalid("size of the packet")
	}
	return h, nil
}

// readIntraPlane reads a plane that has no reference.
//
// Parameters:
//   - f: gets the plane.
//   - plane: the number of the plane.
//   - width, height: the size of the plane.
func (d *decoder) readIntraPlane(f *avutil.Frame, plane, width, height int) error {
	stride := f.Linesize[plane]
	for y := 0; y < height; y += macroblockSize {
		for x := 0; x < width; x += macroblockSize {
			if err := d.readBlock(f.Data[plane][y*stride+x:], stride, &d.intra, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// readBlock reads the vectors of a macroblock. Each vector can be divided into two smaller vectors. All vectors with the same
// size are together in the stream.
//
// Parameters:
//   - dst: the pixels of the macroblock. They have the prediction if there is one.
//   - stride: the distance between two rows of dst.
//   - t: the tables.
//   - isIntra: true if there is no prediction.
func (d *decoder) readBlock(dst []byte, stride int, t *vectorTables, isIntra bool) error {
	const (
		mostVectors = 1<<levels - 1
		// interBias is the code for the mean zero of a vector with a prediction.
		interBias = 256
	)
	var positions [mostVectors]int
	count, end := 1, 1 // The number of vectors, and the end of the vectors with the current size.
	for i, level := 0, levels-1; i < count; i++ {
		for level > 0 {
			if i == end {
				end = count
				if level--; level == 0 {
					break
				}
			}
			if !d.r.Flag() {
				break
			}
			// Divide the vector. An odd size has two parts one above the other.
			step := 1 << (level>>1 + 1)
			if level&1 != 0 {
				step *= stride
			}
			positions[count], positions[count+1] = positions[i], positions[i]+step
			count += 2
			i++
		}
		width, height := vectorSize(level)
		pixels := dst[positions[i]:]
		stages := int(d.r.VLC(t.stages[level])) - 1
		if stages < 0 {
			if isIntra {
				for y := range height {
					clear(pixels[y*stride:][:width])
				}
			}
			continue
		}
		if stages > 0 && level >= bookLevels {
			return picture.Invalid("number of stages")
		}
		mean := int(d.r.VLC(t.means))
		if !isIntra {
			mean -= interBias
			if d.isWrong && (mean == 128 || mean == -128) {
				mean = -mean
			}
		}
		if stages == 0 && isIntra {
			for y := range height {
				row := pixels[y*stride:][:width]
				for x := range row {
					row[x] = uint8(mean)
				}
			}
			continue
		}
		var sum [macroblockSize * macroblockSize]int16
		v := sum[:width*height]
		for x := range v {
			v[x] = int16(mean)
		}
		for stage := range stages {
			entry := t.books[level][(stage*bookSize+int(d.r.Bits(4)))*len(v):][:len(v)]
			for x, b := range entry {
				v[x] += int16(int8(b))
			}
		}
		if isIntra {
			store(pixels, stride, v, width)
		} else {
			add(pixels, stride, v, width)
		}
	}
	return nil
}
