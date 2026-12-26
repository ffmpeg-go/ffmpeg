// Canopus HQ and HQA decoder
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

// Ported to Go from libavcodec/hq_hqa.c and libavcodec/hq_hqadsp.c in FFmpeg 9.1.

package canopus

import (
	_ "embed"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// macroblocks has the column and the row of each macroblock, in the sequence of the stream, for all profiles of HQ.
//
//go:embed macroblocks.bin
var macroblocks string

// profile is a size of the picture in HQ. A slice has the macroblocks of a number of groups.
type profile struct {
	start         int // The index of the first macroblock in the list, in bytes.
	width, height int
	slices        int
	groupSize     int // The number of macroblocks in a group.
	groups        int
}

// profiles has the profiles of HQ. The profile 0 is for the numbers that are not known.
var profiles = [22]profile{
	{63770, 160, 120, 8, 10, 8}, {0, 720, 480, 8, 25, 54}, {2700, 720, 486, 8, 15, 93}, {5490, 720, 576, 8, 20, 81},
	{8730, 960, 720, 12, 25, 108}, {14130, 1280, 720, 16, 25, 144}, {21330, 1280, 1080, 16, 20, 272},
	{32210, 1440, 1080, 16, 24, 255}, {44450, 1920, 1080, 20, 24, 340}, {60770, 640, 480, 8, 25, 48}, {63170, 320, 240, 8, 25, 12},
	{63770, 160, 120, 8, 10, 8}, {63930, 800, 600, 8, 25, 76}, {67730, 352, 480, 8, 20, 33}, {69050, 352, 240, 8, 22, 15},
	{69710, 352, 288, 8, 18, 22}, {70502, 176, 144, 8, 9, 11}, {70700, 1280, 1024, 16, 20, 256}, {80940, 1280, 960, 16, 25, 192},
	{90540, 1024, 768, 16, 24, 128}, {96684, 704, 480, 8, 20, 66}, {99324, 704, 576, 8, 24, 66},
}

var (
	hqPlaces  = newPlaces(1, 0, 2, 1)
	hqaPlaces = newPlaces(1, 3, 0, 2, 1)
)

// hq decodes HQ and HQA. All pictures are independent. The macroblocks of a slice are at positions all over the picture.
type hq struct {
	reader
	*hqTables
	frame *avutil.Frame // The picture that ReadPicture decodes.
}

// openHQ makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openHQ(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	return &hq{reader: reader{picture.NewBase(stream)}, hqTables: newHQTables()}, nil
}

// ReadPicture implements [picture.Reader].
func (d *hq) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	data, err := d.readInfo(packet.Data)
	if err != nil {
		return nil, err
	}
	if len(data) < 4 {
		return nil, picture.Invalid("size of the packet")
	}
	d.frame = nil
	switch {
	case string(data[:3]) == "UVC":
		err = d.readHQ(data[4:], int(data[3]))
	case string(data[:4]) == "HQA1":
		err = d.readHQA(data[4:])
	default:
		err = picture.Invalid("header")
	}
	if err != nil && d.frame != nil {
		d.frame.Release()
		return nil, err
	}
	return d.frame, err
}

// readHQ reads a picture of HQ.
//
// Parameters:
//   - data: the data after the tag.
//   - number: the number of the profile.
func (d *hq) readHQ(data []byte, number int) (err error) {
	if number >= len(profiles) {
		number = 0
	}
	p := &profiles[number]
	b := bitio.NewBytes(data)
	if b.Left() < 3*(p.slices+1) {
		return picture.Invalid("size of the packet")
	}
	if err := d.SetSize(p.width, p.height); err != nil {
		return err
	}
	d.Stream.PixelFormat = avutil.PixelFormatYUV422P
	if d.frame, err = d.NewBlockFrame(d.Stream.Width, d.Stream.Height); err != nil {
		return err
	}
	offsets := make([]uint32, p.slices+1)
	for i := range offsets {
		offsets[i] = b.Big24()
	}
	positions := macroblocks[p.start:]
	return readSlices(data, offsets, func(slice int, r *bitio.Reader) error {
		first, last := p.groups*slice/p.slices*p.groupSize, p.groups*(slice+1)/p.slices*p.groupSize
		for i := first; i < last; i++ {
			quantizer, isInterlaced := int(r.Bits(4)), r.Flag()
			err := d.readMacroblock(r, hqPlaces, quantizer, isInterlaced, 1<<len(hqPlaces)-1,
				int(positions[2*i])*macroblockSize, int(positions[2*i+1])*macroblockSize)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// readHQA reads a picture of HQA. The parameter is the same as for [hq.readHQ].
func (d *hq) readHQA(data []byte) (err error) {
	const slices = 8
	b := bitio.NewBytes(data)
	if b.Left() < 8+4*(slices+1) {
		return picture.Invalid("size of the packet")
	}
	width, height := int(b.Big16()), int(b.Big16())
	if err := d.SetSize(width, height); err != nil {
		return err
	}
	quantizer := int(b.Byte())
	b.Skip(3)
	if quantizer >= len(hqQuantizers) {
		return picture.Invalid("quantizer")
	}
	d.Stream.PixelFormat = avutil.PixelFormatYUVA422P
	if d.frame, err = d.NewBlockFrame(d.Stream.Width, d.Stream.Height); err != nil {
		return err
	}
	var offsets [slices + 1]uint32
	for i := range offsets {
		offsets[i] = b.Big32()
	}
	return readSlices(data, offsets[:], func(slice int, r *bitio.Reader) error {
		for y := 0; y < height; y += macroblockSize {
			for x := (slice*macroblockSize + y*3) & 0x70; x < width; x += slices * macroblockSize {
				if r.Left() < 1 {
					return picture.Invalid("size of the slice")
				}
				pattern := readPattern(r, hqaPlaces)
				isInterlaced := pattern != 0 && r.Flag()
				if err := d.readMacroblock(r, hqaPlaces, quantizer, isInterlaced, pattern, x, y); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// readSlices reads the slices of a picture. If the position of a slice is not correct, the rest of the picture has no data.
//
// Parameters:
//   - data: the data after the tag of the picture.
//   - offsets: the position of each slice, and of the end of the last one. They start at the tag.
//   - read: reads the slice with a number.
func readSlices(data []byte, offsets []uint32, read func(slice int, r *bitio.Reader) error) error {
	const tagSize = 4
	for i := range len(offsets) - 1 {
		first, last := offsets[i]-tagSize, offsets[i+1]-tagSize
		if first < uint32(3*len(offsets)) || first >= last || uint64(last) > uint64(len(data)+tagSize) {
			return nil
		}
		// The last slice can end after the packet.
		r := bitio.NewReader(data[min(int(first), len(data)):min(int(last), len(data))])
		if err := read(i, &r); err != nil {
			return err
		}
	}
	return nil
}

// readMacroblock reads the blocks of a macroblock and writes them to the picture.
//
// Parameters:
//   - r: the bitstream.
//   - places: the positions of the blocks. If the first plane is alpha, the picture is an HQA picture.
//   - number: the number of the quantizer.
//   - isInterlaced: refer to [place.find].
//   - pattern: has a bit for each block that has data.
//   - x, y: the position of the macroblock in the picture.
func (d *hq) readMacroblock(r *bitio.Reader, places []place, number int, isInterlaced bool, pattern, x, y int) error {
	const black = -128 << 6
	isHQA := places[0].plane != 0
	var list [12][64]int16
	for i := range places {
		if pattern>>i&1 == 0 {
			list[i][0] = black
			continue
		}
		// The quantizer is after the mean value in HQ, and before it in HQA.
		quantizer, mean := uint32(0), int32(0)
		if isHQA {
			quantizer = r.Bits(2)
		}
		mean = r.Signed(9)
		if !isHQA {
			quantizer = r.Bits(2)
		}
		chroma := 0
		if places[i].isChroma() {
			chroma = 1
		}
		list[i][0] = int16(mean * 64)
		if !d.readCoefficients(r, &list[i], &d.matrices[hqQuantizers[number][quantizer]][chroma]) {
			return picture.Invalid("code")
		}
	}
	for i := range places {
		p := &places[i]
		offset, stride := p.find(x, y, d.frame.Linesize[p.plane], isInterlaced)
		transformHQ(&list[i], d.frame.Data[p.plane][offset:], stride)
	}
	return nil
}

// readCoefficients reads the coefficients of a block. It returns false if a code is not correct.
//
// Parameters:
//   - r: the bitstream.
//   - block: gets the coefficients.
//   - matrix: the quantizers.
func (d *hq) readCoefficients(r *bitio.Reader, block *[64]int16, matrix *[64]int32) bool {
	for position := 0; ; {
		level, distance := readCoefficient(r, d.coefficients)
		if distance == 0 {
			return false
		}
		if position += distance; position >= len(block) {
			return true
		}
		block[blocks.Zigzag[position]&63] = int16(level * matrix[position] >> 12)
	}
}

// multiply returns the high half of a product.
//
// Parameters:
//   - v: the value.
//   - factor: the factor, as a number of 1/65536.
func multiply(v, factor int32) int32 { return v * factor >> 16 }

// The factors of the inverse transform of HQ.
const (
	hqFactor1 = 17734 // 1.082 / 4
	hqFactor2 = 30274 // 1.847 / 4
	hqFactor3 = 23170 // 1.414 / 4
	hqFactor4 = 21407 // 2.613 / 8
)

// transformHQ does the inverse transform of a block and writes the samples.
//
// Parameters:
//   - block: the coefficients. The function changes them.
//   - dst: gets the samples.
//   - stride: the distance between two rows.
func transformHQ(block *[64]int16, dst []byte, stride int) {
	for i := 0; i < len(block); i += 8 {
		row := (*[8]int16)(block[i:])
		s0, s1, s2, s3 := int32(row[0]), int32(row[1]), int32(row[2]), int32(row[3])
		s4, s5, s6, s7 := int32(row[4]), int32(row[5]), int32(row[6]), int32(row[7])
		o1, o2, o3, o4 := transformOdd(s5-s3, s5+s3, s1-s7, s1+s7, 2, 0)
		a, b := s2+s6, s2-s6
		c := multiply(b, hqFactor3)*4 - a
		e1, e2, e3, e4 := s0+s4+a, s0-s4+c, s0-s4-c, s0+s4-a
		row[0], row[7] = int16(e1+o1), int16(e1-o1)
		row[1], row[6] = int16(e2+o2), int16(e2-o2)
		row[2], row[5] = int16(e3+o3), int16(e3-o3)
		row[4], row[3] = int16(e4+o4), int16(e4-o4)
	}
	const rounding = 0x2020 // Half of the range of a sample, and the rounding.
	for i := range 8 {
		column := (*[57]int16)(block[i:])
		s0, s1, s2, s3 := int32(column[0]), int32(column[8]), int32(column[16]), int32(column[24])
		s4, s5, s6, s7 := int32(column[32]), int32(column[40]), int32(column[48]), int32(column[56])
		o1, o2, o3, o4 := transformOdd(s5-s3, s5+s3, s1*2-s7>>2, s1*2+s7>>2, 1, 1)
		a, b := (s2+s6>>1)>>1, s2-s6>>1
		c := multiply(b, hqFactor3)*2 - a
		sum, difference := s0>>1+s4>>1+rounding, s0>>1-s4>>1+rounding
		e1, e2, e3, e4 := sum+a, difference+c, difference-c, sum-a
		column[0], column[56] = int16((e1+o1)>>6), int16((e1-o1)>>6)
		column[8], column[48] = int16((e2+o2)>>6), int16((e2-o2)>>6)
		column[16], column[40] = int16((e3+o3)>>6), int16((e3-o3)>>6)
		column[32], column[24] = int16((e4+o4)>>6), int16((e4-o4)>>6)
	}
	for y := range 8 {
		row, src := (*[8]byte)(dst[y*stride:]), (*[8]int16)(block[y*8:])
		for x, v := range src {
			row[x] = pixels.ClipUint8(int(v))
		}
	}
}

// transformOdd does the part of the inverse transform for the odd coefficients.
//
// Parameters:
//   - a, b: the difference and the sum of the coefficients 5 and 3.
//   - c, d: the difference and the sum of the coefficients 1 and 7.
//   - scale: the left shift of the products.
//   - shift: the right shift of the sum.
func transformOdd(a, b, c, d int32, scale, shift uint) (o1, o2, o3, o4 int32) {
	turned := multiply(a+c, hqFactor2)
	low := multiply(c, hqFactor1) - turned
	high := turned - multiply(a, hqFactor4)*2
	o1 = (d + b) >> shift
	o2 = high<<scale - o1
	o3 = multiply(d-b, hqFactor3)<<scale - o2
	return o1, o2, o3, low<<scale + o3
}
