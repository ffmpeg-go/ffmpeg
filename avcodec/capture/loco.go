// LOCO codec decoder
// Copyright (c) 2005 Konstantin Shishkov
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

// Ported to Go from libavcodec/loco.c in FFmpeg 9.1.

package capture

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/losslessvideo"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// loco decodes the codec LOCO, which uses the prediction of JPEG-LS. All pictures are independent.
type loco struct {
	picture.Base
	loss      int32 // This value makes each difference larger.
	planes    []int // The sequence of the planes in a packet.
	isFlipped bool
	diffs     []byte // The differences of a row.
}

// openLOCO makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openLOCO(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	const (
		headerSize  = 12
		perfect     = 1 // The version that never has a loss.
		largestLoss = 1 << 16
	)
	header := stream.Extradata
	if len(header) < headerSize {
		return nil, picture.Invalid("size of the header")
	}
	d := &loco{Base: picture.NewBase(stream), diffs: make([]byte, stream.Width)}
	if binary.LittleEndian.Uint32(header) != perfect {
		loss := binary.LittleEndian.Uint32(header[8:])
		if loss > largestLoss {
			return nil, picture.Invalid("loss")
		}
		d.loss = int32(loss)
	}
	switch int32(binary.LittleEndian.Uint32(header[4:])) {
	case -1, 1, 2:
		d.Stream.PixelFormat, d.planes = avutil.PixelFormatYUV422P, []int{0, 1, 2}
	case -2, 3:
		d.Stream.PixelFormat, d.planes, d.isFlipped = avutil.PixelFormatGBRP, []int{1, 0, 2}, true
	case -3, 4:
		d.Stream.PixelFormat, d.planes, d.isFlipped = avutil.PixelFormatGBRAP, []int{1, 0, 2, 3}, true
	case -4, 5:
		d.Stream.PixelFormat, d.planes = avutil.PixelFormatYUV420P, []int{0, 2, 1}
	default:
		return nil, picture.Invalid("pixel format")
	}
	return d, nil
}

// ReadPicture implements [picture.Reader].
func (d *loco) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	if err := d.decode(f, packet.Data); err != nil {
		f.Release()
		return nil, err
	}
	return f, nil
}

// decode decodes a picture.
//
// Parameters:
//   - f: the frame.
//   - data: the packet.
func (d *loco) decode(f *avutil.Frame, data []byte) error {
	descriptor := f.PixelFormat.Descriptor()
	for i, number := range d.planes {
		width, height := f.Width, f.Height
		if !d.isFlipped && number > 0 {
			width, height = width/2, height>>descriptor.ChromaShiftY
		}
		dst := newPlane(f, number, d.isFlipped)
		size, isCorrect := d.decodePlane(&dst, data, width, height)
		if !isCorrect || size > len(data) || size == len(data) && i < len(d.planes)-1 {
			return picture.Invalid("size of the packet")
		}
		data = data[size:]
	}
	if len(d.planes) == 3 && d.isFlipped && f.Width&1 != 0 {
		for number := range d.planes {
			dst := newPlane(f, number, true)
			rotateRows(&dst, f.Width)
		}
	}
	return nil
}

// decodePlane decodes one plane. It returns the number of bytes, and false if there are not sufficient bytes.
//
// Parameters:
//   - dst: the plane.
//   - data: the data.
//   - width, height: the size of the plane.
func (d *loco) decodePlane(dst *plane, data []byte, width, height int) (size int, isCorrect bool) {
	if len(data) == 0 {
		return 0, false
	}
	r := riceReader{Reader: bitio.NewReader(data), sum: 8, count: 1, loss: d.loss}
	diffs := d.diffs[:width]
	for y := range height {
		if !r.readRow(diffs) {
			return 0, false
		}
		if y == 0 {
			losslessvideo.AddLeft(dst.row(0), diffs, gray, allBits)
			continue
		}
		above := dst.row(y - 1)
		n := losslessvideo.Neighbors[uint8]{Left: above[0], Corner: above[0]} // The first prediction is the value above.
		losslessvideo.AddMedian(dst.row(y), above, diffs, &n, allBits, -1)
	}
	return (r.Position() + 7) >> 3, true
}

// rotateRows corrects the RGB pictures with an odd width. The encoder does not write the padding of the rows, thus each row
// starts one more pixel too early.
//
// Parameters:
//   - p: the plane.
//   - width: the number of pixels in a row.
func rotateRows(p *plane, width int) {
	for y := 1; y < p.height && y <= width; y++ {
		row := p.row(y)[:width]
		copy(row, row[y:])
		if y+1 < p.height {
			copy(row[width-y:], p.row(y + 1)[:y])
		}
	}
}

// riceReader reads Golomb-Rice codes. The parameter of the codes changes with the values.
type riceReader struct {
	bitio.Reader
	sum, count int
	loss       int32
	save       int // If it is not negative, a zero has the number of zeros that follow it.
	zeros      int // The number of zeros that follow.
	single     int // The number of zeros since the last different value, if save is negative.
}

// readRow reads the differences of a row. It returns false if there is an error.
//
// Parameters:
//   - row: gets the differences.
func (r *riceReader) readRow(row []byte) bool {
	const (
		noLimit = math.MaxInt32
		runSize = 2 // The parameter for the number of zeros.
		cost    = 3 // The change of save for a short run.
	)
	for x := range row {
		if r.zeros > 0 {
			r.zeros--
			r.update(0)
			row[x] = 0
			continue
		}
		if r.Left() < 1 {
			return false
		}
		v := r.Golomb(r.parameter(), noLimit, 0)
		if v == bitio.NoGolomb {
			return false
		}
		r.update(int((v + 1) >> 1))
		if v != 0 {
			sign := -int32(v & 1)
			row[x] = byte((int32(v>>1) + r.loss) ^ sign)
			if r.single > 2 {
				r.save += r.single
			} else if r.single > 0 {
				r.save -= cost
			}
			r.single = 0
			continue
		}
		row[x] = 0
		if r.save < 0 {
			r.single++
			continue
		}
		run := r.Golomb(runSize, noLimit, 0)
		if run == bitio.NoGolomb {
			return false
		}
		if r.zeros = int(run); r.zeros > 1 {
			r.save += r.zeros + 1
		} else {
			r.save -= cost
		}
	}
	return true
}

// parameter returns the parameter of the next code.
func (r *riceReader) parameter() int {
	const largest = 9
	k := 0
	for v := r.count; r.sum > v && k < largest; v <<= 1 {
		k++
	}
	return k
}

// update changes the state after a value.
//
// Parameters:
//   - v: the absolute value.
func (r *riceReader) update(v int) {
	const most = 16
	r.sum += v
	if r.count++; r.count == most {
		r.sum >>= 1
		r.count >>= 1
	}
}
