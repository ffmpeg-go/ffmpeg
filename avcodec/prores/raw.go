// Decoder for Apple ProRes RAW
// Copyright (c) 2023-2025 Paul B Mahol
// Copyright (c) 2025 Lynne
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

// Ported to Go from libavcodec/prores_raw.c and libavcodec/proresdsp.c in FFmpeg 9.1.

package prores

import (
	"encoding/binary"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	picture.Register(avcodec.Descriptor{Name: "prores_raw", LongName: "Apple ProRes RAW", Options: []string{"threads"}}, openSensor)
}

const (
	tileSize      = 16 // The width and the height of the smallest tile.
	mostTiles     = 4  // The logarithm of the largest number of these in one tile.
	curveSegments = 8
)

// sensorDecoder makes pictures from ProRes RAW packets. The pictures have the samples of a camera sensor.
type sensorDecoder struct {
	picture.Base
	threads picture.Threads

	// These are the properties of the picture.
	curve  [curveSegments + 1]uint16 // The linear value at the start of each segment.
	matrix [64]uint8
	tiles  []tile
	align  int // The logarithm of the number of columns of blocks in most tiles.
}

// tile is a part of a picture.
type tile struct {
	data []byte
	x, y int // The position in samples.
	size int // The logarithm of the number of blocks in each component.
}

// openSensor makes a decoder.
//
// Parameters: refer to [avcodec.DecoderDescriptor].
func openSensor(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
	d := &sensorDecoder{Base: picture.NewBase(stream), threads: picture.ReadThreads(options)}
	switch d.Tag() {
	case "\x00\x00\x00\x00":
	case "aprn":
		d.Stream.Profile = avcodec.KnownGrade(0)
	case "aprh":
		d.Stream.Profile = avcodec.KnownGrade(1)
	default:
		return nil, picture.Unsupported("profile")
	}
	d.Stream.BitsPerRawSample = 16
	d.Stream.PixelFormat = avutil.PixelFormatBAYERRGGB16LE
	d.Stream.Color.Primaries, d.Stream.Color.Space, d.Stream.Color.Transfer = 0, 0, avutil.TransferLinear
	return d, nil
}

// ReadPicture implements [picture.Reader].
func (d *sensorDecoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const start, leastHeader = 8, 62
	data := packet.Data
	if len(data) < start+leastHeader || int(binary.BigEndian.Uint32(data)) != len(data) || string(data[4:8]) != "prrf" {
		return nil, picture.Invalid("header")
	}
	data = data[start:]
	size := int(binary.BigEndian.Uint16(data))
	if size < leastHeader || size > len(data) {
		return nil, picture.Invalid("size of the header")
	}
	crop, color, err := d.readHeader(data[:size:size])
	if err != nil {
		return nil, err
	}
	if err := d.readTiles(data[size:]); err != nil {
		return nil, err
	}
	f, err := d.NewBlockFrame((d.Stream.Width+tileSize-1)&^(tileSize-1), (d.Stream.Height+tileSize-1)&^(tileSize-1))
	if err != nil {
		return nil, err
	}
	f.Width, f.Height, f.Crop = d.Stream.Width, d.Stream.Height, crop
	f.SideData = append(f.SideData, color)
	samples, stride := avutil.View[uint16](f.Data[0]), f.Linesize[0]/2
	d.threads.Each(len(d.tiles), func(i int) { d.decodeTile(&d.tiles[i], samples, stride) })
	f.ApplyCrop(true)
	return f, nil
}

// readHeader reads the header of a picture.
//
// Parameters:
//   - data: the header. Data that are not in it are zero.
func (d *sensorDecoder) readHeader(data []byte) (crop avutil.Crop, color avcodec.FrameRawColor, err error) {
	const black, longest = 0x100, 164
	data = append(data, make([]byte, longest)...)
	if data[3] > 1 {
		return crop, color, picture.Unsupported("version")
	}
	data = data[8:] // The last four bytes are the name of the company.
	// number and fraction read the next number.
	number := func() int {
		v := binary.BigEndian.Uint16(data)
		data = data[2:]
		return int(v)
	}
	fraction := func() avutil.Rational {
		v := math.Float32frombits(binary.BigEndian.Uint32(data))
		data = data[4:]
		return avutil.FromFloat(float64(v), math.MaxInt32)
	}
	width, height := number(), number()
	if width&1 != 0 || height&1 != 0 {
		return crop, color, picture.Invalid("size")
	}
	if width != d.Stream.Width || height != d.Stream.Height {
		if err := d.SetSize(width, height); err != nil {
			return crop, color, err
		}
	}
	crop = avutil.Crop{Left: int(data[0]), Right: int(data[1]), Top: int(data[2]), Bottom: int(data[3])}
	data = data[4:]
	if number()&3 != 0 {
		return crop, color, picture.Unsupported("order of the colors")
	}
	color.Black, color.White = avutil.Rational{Num: black, Den: math.MaxUint16}, avutil.Rational{Num: number() + black, Den: math.MaxUint16}
	color.White.Num &= math.MaxUint16
	color.Red, color.Blue = fraction(), fraction()
	for i := range color.Matrix {
		for j := range color.Matrix[i] {
			color.Matrix[i][j] = fraction()
		}
	}
	color.Gain, color.Temperature = fraction(), number()

	const hasMatrix, hasCurve = 1 << 0, 1 << 4
	flags := number()
	if d.align = flags >> 1 & 7; d.align > mostTiles {
		return crop, color, picture.Invalid("width of the tiles")
	}
	for i := range d.matrix {
		d.matrix[i] = 1
	}
	if flags&hasMatrix != 0 {
		data = data[copy(d.matrix[:], data):]
	}
	for i := range curveSegments {
		d.curve[i] = uint16(256 << i)
		if flags&hasCurve != 0 {
			d.curve[i] = uint16(number())
		}
	}
	if flags&hasCurve == 0 {
		d.curve[0] = 0
	}
	return crop, color, nil
}

// readTiles finds the tiles of a picture. Vendor data can follow them.
//
// Parameters:
//   - data: the sizes of the tiles, and the tiles.
func (d *sensorDecoder) readTiles(data []byte) error {
	columns, rows := (d.Stream.Width+tileSize-1)/tileSize, (d.Stream.Height+tileSize-1)/tileSize
	count := rows * (columns>>d.align + bits.OnesCount(uint(columns&(1<<d.align-1))))
	if len(data) < 2*count {
		return picture.Invalid("number of tiles")
	}
	d.tiles = d.tiles[:0]
	sizes, data := data, data[2*count:]
	for y := range rows {
		// The tiles after the last complete one have one half of the width, one quarter, and so on.
		for x, size := 0, d.align; x < columns; x += 1 << size {
			for columns-x < 1<<size {
				size--
			}
			n := int(binary.BigEndian.Uint16(sizes))
			if n > len(data) || len(data) == 0 {
				return picture.Invalid("size of a tile")
			}
			d.tiles = append(d.tiles, tile{data[:n:n], x * tileSize, y * tileSize, size})
			sizes, data = sizes[2:], data[n:]
		}
	}
	return nil
}

// decodeTile decodes the four components of a tile. The samples do not change if the sizes of the components are incorrect.
//
// Parameters:
//   - t: the tile.
//   - samples: the samples of the picture.
//   - stride: the distance between two rows.
func (d *sensorDecoder) decodeTile(t *tile, samples []uint16, stride int) {
	const leastSize = 8
	data := t.data
	if len(data) < leastSize {
		return
	}
	header, scale := int(data[0]>>3), int32(data[1])
	var sizes [4]int
	rest := len(data) - header
	for i := range 3 {
		sizes[i] = int(binary.BigEndian.Uint16(data[2+2*i:]))
		rest -= sizes[i]
	}
	if sizes[3] = rest; rest < 0 {
		return
	}
	data = data[header:]
	var matrix [64]int32
	for i, v := range d.matrix {
		matrix[i] = int32(int16(int32(v) * scale))
	}
	// Each component has every second sample of every second row. This is the position of the first sample.
	at := t.y*stride + t.x
	for i, first := range [4]int{stride, 1, stride + 1, 0} {
		var list [1 << mostTiles][64]int32
		r := bitio.NewReader(data[:sizes[i]])
		readSensor(&r, list[:1<<t.size])
		for j := range list[:1<<t.size] {
			d.write(samples[at+first+j*tileSize:], 2*stride, &list[j], &matrix)
		}
		data = data[sizes[i]:]
	}
}

// write transforms a block and writes every second sample of the rows.
//
// Parameters:
//   - dst: the samples.
//   - stride: the distance between two rows of the component.
//   - b: the coefficients.
//   - matrix: the factors for the coefficients.
func (d *sensorDecoder) write(dst []uint16, stride int, b, matrix *[64]int32) {
	const (
		middle       = 1 << 15
		fractionBits = 13
	)
	for i := range b {
		b[i] = min(max(b[i]*matrix[i], math.MinInt16), math.MaxInt16)
	}
	blocks.SensorTransform.InverseWide(b)
	for y := range 8 {
		row := dst[y*stride:][:15]
		for x, v := range b[y*8:][:8] {
			// The curve has a straight line in each segment.
			at := uint32(min(max(v+middle, 0), math.MaxUint16))
			segment, part := at>>fractionBits, at&(1<<fractionBits-1)
			first := uint32(d.curve[segment])
			height := uint32(d.curve[segment+1] - d.curve[segment])
			row[2*x] = uint16(min((first<<fractionBits+height*part+1<<(fractionBits-1))>>fractionBits, math.MaxUint16))
		}
	}
}

// A bookRange has the codebook after the numbers from first to the start of the next range.
type bookRange struct {
	first int
	codebook
}

// expandBooks returns the codebook after each number. The last one is also for all larger numbers.
//
// Parameters:
//   - ranges: the codebooks.
func expandBooks(ranges ...bookRange) (books []codebook) {
	for i, r := range ranges {
		end := r.first + 1
		if i+1 < len(ranges) {
			end = ranges[i+1].first
		}
		for range end - r.first {
			books = append(books, r.codebook)
		}
	}
	return books
}

// These are the codes for each type of number.
var (
	sensorFirstMean  = codebook{2, 12, 11}
	sensorSecondMean = codebook{0, 4, 6}
	sensorMeans      = expandBooks(
		bookRange{0, codebook{0, 0, 1}}, bookRange{1, codebook{0, 1, 2}}, bookRange{2, codebook{0, 2, 3}},
		bookRange{3, codebook{0, 3, 3}}, bookRange{6, codebook{0, 4, 4}}, bookRange{12, codebook{0, 6, 7}},
	)
	sensorLevels = expandBooks(
		bookRange{0, codebook{0, 0, 0}}, bookRange{1, codebook{2, 1, 1}}, bookRange{2, codebook{1, 1, 1}},
		bookRange{4, codebook{2, 2, 2}}, bookRange{7, codebook{1, 2, 2}}, bookRange{10, codebook{2, 3, 3}},
		bookRange{18, codebook{1, 3, 3}}, bookRange{20, codebook{2, 4, 4}}, bookRange{42, codebook{3, 5, 5}},
		bookRange{94, codebook{1, 6, 6}},
	)
	sensorRuns = expandBooks(
		bookRange{0, codebook{2, 0, 0}}, bookRange{1, codebook{1, 0, 0}}, bookRange{2, codebook{0, 0, 0}},
		bookRange{4, codebook{2, 1, 1}}, bookRange{6, codebook{1, 1, 1}}, bookRange{8, codebook{0, 1, 1}},
		bookRange{10, codebook{0, 1, 2}}, bookRange{12, codebook{2, 2, 2}}, bookRange{13, codebook{0, 2, 2}},
		bookRange{25, codebook{0, 2, 3}}, bookRange{27, codebook{0, 4, 4}},
	)
	sensorCounts = expandBooks(
		bookRange{0, codebook{1, 0, 0}}, bookRange{1, codebook{1, 1, 1}}, bookRange{2, codebook{2, 2, 2}},
		bookRange{4, codebook{1, 2, 2}}, bookRange{6, codebook{4, 3, 3}}, bookRange{8, codebook{2, 3, 3}},
		bookRange{14, codebook{0, 3, 3}},
	)
)

// longestSensorCode is the largest number of bits in a code.
const longestSensorCode = 32

// readSensor reads the coefficients of a component. The function stops at the end of the data or at a damaged code. The other
// coefficients are zero.
//
// Parameters:
//   - r: the bitstream.
//   - list: gets the coefficients. The number of blocks is a power of two.
func readSensor(r *bitio.Reader, list [][64]int32) {
	code := sensorFirstMean.read(r, longestSensorCode)
	if code < 0 {
		return
	}
	mean := int32(code>>1 ^ -(code & 1))
	list[0][0] = mean
	isNegative := false // A difference usually has the same sign as the last one.
	for i := 1; i < len(list); i++ {
		book := &sensorSecondMean
		if i > 1 {
			book = &sensorMeans[min((code+1)>>1, len(sensorMeans)-1)]
		}
		if code = book.read(r, longestSensorCode); code < 0 {
			return
		}
		difference := int32((code + 1) >> 1)
		if isNegative != (code&1 != 0) {
			difference = -difference
		}
		isNegative = difference < 0
		mean += difference
		list[i][0] = mean
	}

	mask, shift := len(list)-1, bits.TrailingZeros(uint(len(list)))
	last := 64 * len(list)
	levels, runs, counts := &codebook{0, 1, 3}, &codebook{}, &codebook{0, 2, 4}
	// put reads the coefficient at a position. It returns the size of the coefficient, or a negative number.
	put := func(at int) int {
		level := levels.read(r, longestSensorCode)
		if level < 0 {
			return level
		}
		levels = &sensorLevels[min(level, len(sensorLevels)-1)]
		v := int32(level + 1)
		if r.Flag() {
			v = -v
		}
		list[at&mask][interlacedOrder[at>>shift]] = v
		return level
	}
	// The coefficients are in groups without zeros. Zeros and one coefficient follow each group.
	for at := len(list); at < last; at++ {
		count := counts.read(r, longestSensorCode)
		if count < 0 {
			return
		}
		for range count {
			if put(at) < 0 {
				return
			}
			if at++; at == last {
				return
			}
		}
		run := runs.read(r, longestSensorCode)
		if run < 0 {
			return
		}
		runs = &sensorRuns[min(run, len(sensorRuns)-1)]
		if at += run + 1; at >= last {
			return
		}
		level := put(at)
		if level < 0 {
			return
		}
		counts = &sensorCounts[min(level, len(sensorCounts)-1)]
	}
}
