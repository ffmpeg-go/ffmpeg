// Decoder for Apple ProRes
// Copyright (c) 2010-2011 Maxim Poliakovski
// Copyright (c) 2010-2011 Elvis Presley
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

// Ported to Go from libavcodec/proresdec.c and libavcodec/proresdata.c in FFmpeg 9.1.

package prores

import (
	"encoding/binary"
	"math/bits"
	"sync/atomic"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	picture.Register(avcodec.Descriptor{Name: "prores", LongName: "Apple ProRes (iCodec Pro)", Options: []string{"threads"}}, openDecoder)
}

// scanOrder is the order in which a picture has its rows.
type scanOrder int

const (
	progressive scanOrder = iota
	topFirst
	bottomFirst
)

// These are the largest sizes of a slice.
const (
	mostMacroblocks = 8
	mostBlocks      = 4 * mostMacroblocks
)

// progressiveOrder and interlacedOrder have the positions of the coefficients.
var (
	progressiveOrder = [64]uint8{
		0, 1, 8, 9, 2, 3, 10, 11, 16, 17, 24, 25, 18, 19, 26, 27, 4, 5, 12, 20, 13, 6, 7, 14, 21, 28, 29, 22, 15, 23, 30, 31,
		32, 33, 40, 48, 41, 34, 35, 42, 49, 56, 57, 50, 43, 36, 37, 44, 51, 58, 59, 52, 45, 38, 39, 46, 53, 60, 61, 54, 47, 55, 62, 63,
	}
	interlacedOrder = [64]uint8{
		0, 8, 1, 9, 16, 24, 17, 25, 2, 10, 3, 11, 18, 26, 19, 27, 32, 40, 33, 34, 41, 48, 56, 49, 42, 35, 43, 50, 57, 58, 51, 59,
		4, 12, 5, 6, 13, 20, 28, 21, 14, 7, 15, 22, 29, 36, 44, 37, 30, 23, 31, 38, 45, 52, 60, 53, 46, 39, 47, 54, 61, 62, 55, 63,
	}
)

// decoder makes pictures from ProRes packets.
type decoder struct {
	picture.Base
	threads   picture.Threads
	transform *blocks.DeepTransform

	// These are the properties of the picture.
	scan          scanOrder
	order         *[64]uint8
	alphaBits     int // It is zero if there is no alpha plane.
	hasFullChroma bool
	luma, chroma  [64]uint8 // The quantizer matrices.
	planes        [4][]uint16
	strides       [4]int // The distances between the rows of one field, in samples.
	slices        []slice
}

// slice is a part of a row of macroblocks.
type slice struct {
	data        []byte
	x, y, count int // The position and the size in macroblocks.
}

// openDecoder makes a decoder.
//
// Parameters: refer to [avcodec.DecoderDescriptor].
func openDecoder(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
	d := &decoder{Base: picture.NewBase(stream), threads: picture.ReadThreads(options), transform: &blocks.ProRes10}
	d.Stream.BitsPerRawSample = 10
	d.Stream.Profile = avcodec.Grade{}
	for i, tag := range [...]string{"apco", "apcs", "apcn", "apch", "ap4h", "ap4x"} {
		if d.Tag() != tag {
			continue
		}
		if d.Stream.Profile = avcodec.KnownGrade(i); i >= 4 {
			d.Stream.BitsPerRawSample, d.transform = 12, &blocks.ProRes12
		}
	}
	return d, nil
}

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const boxHeader, smallest = 8, 28
	data := packet.Data
	if len(data) < smallest || string(data[4:8]) != "icpf" {
		return nil, picture.Invalid("header")
	}
	data = data[boxHeader:]
	size, err := d.readHeader(data)
	if err != nil {
		return nil, err
	}
	data = data[size:]
	// The last blocks can be partially outside of the picture.
	height := (d.Stream.Height + 15) &^ 15
	if d.scan != progressive {
		height = (d.Stream.Height + 31) &^ 31
	}
	f, err := d.NewBlockFrame((d.Stream.Width+15)&^15, height)
	if err != nil {
		return nil, err
	}
	f.Width, f.Height = d.Stream.Width, d.Stream.Height
	f.Interlaced, f.TopFieldFirst = d.scan != progressive, d.scan == topFirst
	if data, err = d.readField(f, data, f.Interlaced && !f.TopFieldFirst); err == nil && f.Interlaced && len(data) > 0 {
		_, err = d.readField(f, data, f.TopFieldFirst)
	}
	if err != nil {
		f.Release()
		return nil, err
	}
	return f, nil
}

// readHeader reads the header of a picture and returns its size.
//
// Parameters:
//   - data: the bytes from the start of the header.
func (d *decoder) readHeader(data []byte) (int, error) {
	const (
		fixedSize  = 20
		matrixSize = 64
		usual      = 4 // The usual number in a quantizer matrix.
	)
	size := int(binary.BigEndian.Uint16(data))
	if size > len(data) {
		return 0, picture.Invalid("size of the header")
	}
	if binary.BigEndian.Uint16(data[2:]) > 1 {
		return 0, picture.Unsupported("version")
	}
	width, height := int(binary.BigEndian.Uint16(data[8:])), int(binary.BigEndian.Uint16(data[10:]))
	if width != d.Stream.Width || height != d.Stream.Height {
		if err := d.SetSize(width, height); err != nil {
			return 0, err
		}
	}
	d.scan, d.order = scanOrder(data[12]>>2&3), &interlacedOrder
	if d.scan == progressive {
		d.order = &progressiveOrder
	}
	switch data[17] & 15 {
	case 0:
		d.alphaBits = 0
	case 1:
		d.alphaBits = 8
	case 2:
		d.alphaBits = 16
	default:
		return 0, picture.Invalid("type of the alpha plane")
	}
	d.hasFullChroma = data[12]>>6 == 3
	d.setFormat()
	color := &d.Stream.Color
	color.Primaries = avutil.FromColorCode[avutil.ColorPrimaries](int(data[14]))
	color.Transfer = avutil.FromColorCode[avutil.ColorTransfer](int(data[15]))
	color.Space, color.Range = avutil.FromColorCode[avutil.ColorSpace](int(data[16])), avutil.RangeLimited

	const hasChroma, hasLuma = 1, 2
	flags := data[19]
	data = data[fixedSize:]
	for i := range d.luma {
		d.luma[i] = usual
	}
	if flags&hasLuma != 0 {
		if len(data) < matrixSize {
			return 0, picture.Invalid("size of the matrix")
		}
		data = data[copy(d.luma[:], data):]
	}
	d.chroma = d.luma
	if flags&hasChroma != 0 {
		if len(data) < matrixSize {
			return 0, picture.Invalid("size of the matrix")
		}
		copy(d.chroma[:], data)
	}
	return size, nil
}

// setFormat sets the pixel format from the properties of the picture.
func (d *decoder) setFormat() {
	formats := [2][2][2]avutil.PixelFormat{
		{{avutil.PixelFormatYUV422P10LE, avutil.PixelFormatYUV422P12LE}, {avutil.PixelFormatYUV444P10LE, avutil.PixelFormatYUV444P12LE}},
		{{avutil.PixelFormatYUVA422P10LE, avutil.PixelFormatYUVA422P12LE}, {avutil.PixelFormatYUVA444P10LE, avutil.PixelFormatYUVA444P12LE}},
	}
	alpha, full, deep := 0, 0, 0
	if d.alphaBits != 0 {
		alpha = 1
	}
	if d.hasFullChroma {
		full = 1
	}
	if d.Stream.BitsPerRawSample == 12 {
		deep = 1
	}
	d.Stream.PixelFormat = formats[alpha][full][deep]
}

// readField decodes a field or a complete picture. It returns the bytes after it. A damaged slice is not an error if another one is
// correct.
//
// Parameters:
//   - f: gets the samples.
//   - data: the bytes from the start of the field.
//   - isLower: the first row of the field is the second one of the picture.
func (d *decoder) readField(f *avutil.Frame, data []byte, isLower bool) (rest []byte, err error) {
	size, err := d.readSlices(data)
	if err != nil {
		return nil, err
	}
	d.planes = [4][]uint16{}
	for i, plane := range f.Data {
		if len(plane) == 0 || i >= len(d.planes) {
			break
		}
		d.planes[i], d.strides[i] = avutil.View[uint16](plane), f.Linesize[i]/2
		if isLower {
			d.planes[i] = d.planes[i][d.strides[i]:]
		}
		if d.scan != progressive {
			d.strides[i] *= 2
		}
	}
	var correct atomic.Bool
	d.threads.Each(len(d.slices), func(i int) {
		if d.decodeSlice(&d.slices[i]) {
			correct.Store(true)
		}
	})
	if !correct.Load() {
		return nil, picture.Invalid("slice")
	}
	return data[size:], nil
}

// readSlices reads the header of a field and finds its slices. It returns the size of the field.
//
// Parameters:
//   - data: the bytes from the start of the field.
func (d *decoder) readSlices(data []byte) (int, error) {
	const leastHeader, leastSlice = 8, 6
	if len(data) < leastHeader {
		return 0, picture.Invalid("size of the field")
	}
	header, size := int(data[0]>>3), int(binary.BigEndian.Uint32(data[1:]))
	if header < leastHeader || header > len(data) || size > len(data) {
		return 0, picture.Invalid("size of the field")
	}
	largest := 1 << (data[7] >> 4)
	if largest > mostMacroblocks || data[7]&15 != 0 {
		return 0, picture.Unsupported("size of a slice")
	}
	width, height := (d.Stream.Width+15)>>4, (d.Stream.Height+15)>>4
	if d.scan != progressive {
		height = (d.Stream.Height + 31) >> 5
	}
	// The header also has the number of slices, but other decoders ignore it.
	count := height * (width/largest + bits.OnesCount(uint(width%largest)))
	if count == 0 || header+2*count > len(data) {
		return 0, picture.Invalid("number of slices")
	}
	d.slices = d.slices[:0]
	sizes, rest := data[header:], data[header+2*count:]
	for y := range height {
		for x, step := 0, largest; x < width; x += step {
			for width-x < step {
				step >>= 1
			}
			n := int(binary.BigEndian.Uint16(sizes))
			if n < leastSlice || n > len(rest) {
				return 0, picture.Invalid("size of a slice")
			}
			d.slices = append(d.slices, slice{rest[:n:n], x, y, step})
			sizes, rest = sizes[2:], rest[n:]
		}
	}
	return size, nil
}

// decodeSlice decodes all planes of a slice. The result is false if the slice is damaged.
//
// Parameters:
//   - s: the slice.
func (d *decoder) decodeSlice(s *slice) bool {
	const smallQuantizers, largest = 128, 224 // The steps of the quantizer are larger after the small ones.
	data := s.data
	header, quantizer := int(data[0]>>3), min(max(int(data[1]), 1), largest)
	if quantizer > smallQuantizers {
		quantizer = (quantizer - 96) << 2
	}
	sizes := [3]int{int(binary.BigEndian.Uint16(data[2:])), int(binary.BigEndian.Uint16(data[4:]))}
	if sizes[2] = len(data) - sizes[0] - sizes[1] - header; header > 7 && len(data) >= 8 {
		sizes[2] = int(binary.BigEndian.Uint16(data[6:]))
	}
	if sizes[2] < 0 || header+sizes[0]+sizes[1]+sizes[2] > len(data) {
		return false
	}
	data = data[header:]
	var luma, chroma [64]int16
	for i := range luma {
		luma[i], chroma[i] = int16(int(d.luma[i])*quantizer), int16(int(d.chroma[i])*quantizer)
	}
	if !d.decodePlane(s, 0, data[:sizes[0]], &luma) {
		return false
	}
	data = data[sizes[0]:]
	for plane := 1; plane < 3; plane++ {
		if !d.decodePlane(s, plane, data[:sizes[plane]], &chroma) {
			return false
		}
		data = data[sizes[plane]:]
	}
	if d.alphaBits != 0 && len(data) > 0 {
		d.decodeAlpha(s, data)
	}
	return true
}

// decodePlane decodes one of the planes with a transform. The result is false if the data are damaged.
//
// Parameters:
//   - s: the slice.
//   - plane: the number of the plane.
//   - data: the coefficients. The chroma can have none.
//   - matrix: the factors for the coefficients.
func (d *decoder) decodePlane(s *slice, plane int, data []byte, matrix *[64]int16) bool {
	columns := 2 // The number of blocks next to each other in a macroblock.
	if plane > 0 && !d.hasFullChroma {
		columns = 1
	}
	count := 2 * columns * s.count
	var list [mostBlocks]blocks.Block
	if plane == 0 || len(data) > 0 {
		r := bitio.NewReader(data)
		if !readMeans(&r, list[:count]) || !d.readOthers(&r, list[:count]) {
			return false
		}
	}
	stride := d.strides[plane]
	dst := d.planes[plane][16*s.y*stride+8*columns*s.x:]
	for i := range list[:count] {
		b := &list[i]
		for j := range b {
			b[j] *= matrix[j]
		}
		x, y := i/(2*columns)*columns+i%columns, i/columns&1
		if plane > 0 { // The chroma blocks have a different order.
			x, y = i/2, i&1
		}
		d.transform.Write(dst[8*(y*stride+x):], stride, b)
	}
	return true
}

// A codebook tells how the bitstream has the numbers of one type. Small numbers have a Rice code, and the others have an exponential
// Golomb code.
type codebook struct {
	switchBits uint8 // The largest number of zeros at the start of a Rice code.
	rice       uint8 // The number of bits after the prefix of a Rice code.
	golomb     uint8 // The order of the exponential Golomb code.
}

// These are the codes for each type of number. Except for the first one, the code depends on the last number of the same type.
var (
	firstMean  = codebook{0, 5, 6}
	meanBooks  = [7]codebook{{0, 0, 1}, {0, 1, 2}, {0, 1, 2}, {1, 2, 3}, {1, 2, 3}, {0, 3, 4}, {0, 3, 4}}
	runBooks   = [16]codebook{{2, 0, 1}, {2, 0, 1}, {1, 0, 1}, {1, 0, 1}, {0, 0, 1}, {1, 1, 2}, {1, 1, 2}, {1, 1, 2}, {1, 1, 2}, {0, 1, 2}, {0, 1, 2}, {0, 1, 2}, {0, 1, 2}, {0, 1, 2}, {0, 1, 2}, {0, 2, 3}}
	levelBooks = [10]codebook{{0, 0, 1}, {2, 0, 2}, {1, 0, 1}, {2, 0, 1}, {0, 0, 1}, {0, 1, 2}, {0, 1, 2}, {0, 1, 2}, {0, 1, 2}, {0, 2, 3}}
)

// longestCode is the largest number of bits in a code.
const longestCode = 31

// read reads a number. It is negative if the code is damaged.
//
// Parameters:
//   - r: the bitstream.
//   - most: the largest number of bits in a code.
func (c *codebook) read(r *bitio.Reader, most int) int {
	next := r.Peek(32)
	zeros := bits.LeadingZeros32(next)
	if zeros <= int(c.switchBits) {
		size := zeros + 1 + int(c.rice)
		r.Skip(size)
		return zeros<<c.rice + int(next>>(32-size))&(1<<c.rice-1)
	}
	size := int(c.golomb) - int(c.switchBits) + 2*zeros
	if size > most {
		return -1
	}
	r.Skip(size)
	return int(next>>(32-size)) - 1<<c.golomb + (int(c.switchBits)+1)<<c.rice
}

// readMeans reads the first coefficients of the blocks. The result is false if a code is damaged.
//
// Parameters:
//   - r: the bitstream.
//   - list: gets the coefficients.
func readMeans(r *bitio.Reader, list []blocks.Block) bool {
	code := firstMean.read(r, longestCode)
	if code < 0 {
		return false
	}
	mean := int16(code>>1 ^ -(code & 1))
	list[0][0] = mean
	code = 5
	isNegative := false // A difference usually has the same sign as the last one.
	for i := 1; i < len(list); i++ {
		if code = meanBooks[min(code, len(meanBooks)-1)].read(r, longestCode); code < 0 {
			return false
		}
		if code == 0 {
			isNegative = false
		} else if code&1 != 0 {
			isNegative = !isNegative
		}
		if difference := int16((code + 1) >> 1); isNegative {
			mean -= difference
		} else {
			mean += difference
		}
		list[i][0] = mean
	}
	return true
}

// readOthers reads the other coefficients of the blocks. The bitstream has the coefficients with the same position together. The
// result is false if a code is damaged.
//
// Parameters:
//   - r: the bitstream.
//   - list: gets the coefficients. The number of blocks is a power of two.
func (d *decoder) readOthers(r *bitio.Reader, list []blocks.Block) bool {
	run, level := 4, 2
	mask, shift := len(list)-1, bits.TrailingZeros(uint(len(list)))
	for at := mask; ; {
		if left := r.Left(); left <= 0 || left < 32 && r.Peek(left) == 0 {
			return true
		}
		if run = runBooks[min(run, len(runBooks)-1)].read(r, longestCode); run < 0 {
			return false
		}
		if at += run + 1; at >= 64*len(list) {
			return false
		}
		if level = levelBooks[min(level, len(levelBooks)-1)].read(r, longestCode); level < 0 {
			return false
		}
		level++
		v := int16(level)
		if r.Flag() {
			v = -v
		}
		list[at&mask][d.order[at>>shift]] = v
	}
}

// decodeAlpha decodes the alpha plane of a slice, which has no loss.
//
// Parameters:
//   - s: the slice.
//   - data: the codes.
func (d *decoder) decodeAlpha(s *slice, data []byte) {
	r := bitio.NewReader(data)
	var samples [mostBlocks * 64]uint16
	width := 16 * s.count
	d.readAlpha(&r, samples[:16*width])
	stride := d.strides[3]
	dst := d.planes[3][16*(s.y*stride+s.x):]
	for y := range 16 {
		copy(dst[y*stride:][:width], samples[y*width:])
	}
}

// readAlpha reads the codes of an alpha plane.
//
// Parameters:
//   - r: the bitstream.
//   - dst: gets the samples.
func (d *decoder) readAlpha(r *bitio.Reader, dst []uint16) {
	largest, differenceBits := 1<<d.alphaBits-1, 4
	if d.alphaBits == 16 {
		differenceBits = 7
	}
	alpha := largest
	for len(dst) > 0 {
		var value uint16
		for hasNext := true; hasNext; hasNext = len(dst) > 0 && r.Left() > 0 && r.Flag() {
			var v int
			if r.Flag() {
				v = int(r.Bits(d.alphaBits))
			} else {
				code := int(r.Bits(differenceBits))
				if v = (code + 2) >> 1; code&1 != 0 {
					v = -v
				}
			}
			alpha = (alpha + v) & largest
			value = d.alphaSample(alpha)
			dst[0], dst = value, dst[1:]
		}
		// The last value can come more than one time.
		run := int(r.Bits(4))
		if run == 0 {
			run = int(r.Bits(11))
		}
		run = min(run, len(dst))
		for i := range dst[:run] {
			dst[i] = value
		}
		dst = dst[run:]
	}
}

// alphaSample returns the sample for an alpha value.
//
// Parameters:
//   - v: the value.
func (d *decoder) alphaSample(v int) uint16 {
	depth := d.Stream.BitsPerRawSample
	if d.alphaBits == 16 {
		return uint16(v >> (16 - depth))
	}
	return uint16(v<<(depth-8) | v>>(16-depth))
}
