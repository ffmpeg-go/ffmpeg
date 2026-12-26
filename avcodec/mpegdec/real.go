// RealVideo 1 and 2
// Copyright (c) 2000,2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer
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

// Ported to Go from libavcodec/rv10.c in FFmpeg 9.1.

package mpegdec

import (
	"encoding/binary"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// realMeanCodes returns the codes for the differences of the mean values in RealVideo 1. The list does not have the code with 18
// bits. Refer to [real.readDifference].
//
// Parameters:
//   - counts: the number of codes with each length. The first length is 2.
//   - ranges: the number of values of [realMeanRanges] in the table.
func realMeanCodes(counts [15]int, ranges int) []bitio.Code {
	var lengths []int8
	for i, count := range counts {
		for range count {
			lengths = append(lengths, int8(i+2))
		}
	}
	var symbols []uint8
	for _, r := range realMeanRanges[:ranges] {
		for i := range r.count {
			symbols = append(symbols, uint8(r.first-i))
		}
	}
	return bitio.CodesFromLengths(lengths, symbols)
}

// realMeanRanges has the differences in the sequence of their codes. Each range starts at the first value and goes down. The
// values are modulo 256.
var realMeanRanges = [...]struct{ first, count int }{
	{0, 1}, {1, 1}, {255, 1}, {3, 2}, {254, 2}, {7, 4}, {252, 4}, {15, 8}, {248, 8}, {31, 16}, {240, 16}, {63, 32}, {224, 32},
	{127, 64}, {192, 64}, {255, 128}, {128, 128}, {127, 256}, {128, 256},
}

// realMeanCounts has the number of the codes with each length for the luma and for the chroma. Refer to [realMeanCodes].
var realMeanCounts = [2][15]int{
	{1, 0, 2, 4, 8, 16, 32, 0, 64, 0, 128, 0, 256, 0, 512},
	{1, 2, 4, 0, 8, 0, 16, 0, 32, 0, 64, 0, 128, 0, 256},
}

// realMeans returns the tables for the differences of the mean values.
var realMeans = sync.OnceValue(func() (tables [2]*bitio.VLC) {
	for i, counts := range realMeanCounts {
		tables[i] = bitio.MustVLC(9, realMeanCodes(counts, len(realMeanRanges)-2*i)) // The last ranges are only for the luma.
	}
	return tables
})

// real is the decoder for RealVideo 1 and 2. These formats have the macroblocks of H.263 in other containers.
//
// A packet starts with a list of slices. A slice can have the end of its data in the subsequent slice.
type real struct {
	h263
	minor                   int // The minor version of the stream.
	firstWidth, firstHeight int // The size of the first picture, to which the stream can go back.

	isOpen     bool    // The current picture is not complete.
	usesDeltas bool    // The stream has the differences between the mean values.
	isMeanRead [3]bool // The first mean value of a plane is not in the slice, but in its header.
	time       int     // The time of the last picture in the stream.
	available  int     // The number of bits up to the end of the slice.
	total      int     // The number of bits up to the end of the subsequent slice.
}

// openReal returns a decoder for RealVideo 1 or 2.
//
// Parameters: refer to [avcodec.DecoderDescriptor].
func openReal(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	const least = 8 // The size of the extradata.
	if len(stream.Extradata) < least {
		return nil, picture.Invalid("extradata")
	}
	d := new(real)
	d.initializeH263(stream, d)
	d.noFlush = true
	d.firstWidth, d.firstHeight = d.width, d.height
	d.hasLongVectors = stream.Extradata[3]&1 != 0
	version := binary.BigEndian.Uint32(stream.Extradata[4:])
	major, micro := version>>28, version>>12&0xFF
	d.minor = int(version >> 20 & 0xFF)
	switch major {
	case 1:
		d.usesDeltas, d.overlaps = micro != 0, micro == 2
	case 2:
		d.lowDelay = d.minor < 2
	default:
		return nil, picture.Unsupported("a version of RealVideo")
	}
	if stream.ID == avcodec.RV10 {
		d.readEscape, d.readMean = readRealEscape, d.readRealMean
	} else {
		d.modifiesQuantizer, d.chromaQuantizers = true, &mpegtables.ModifiedChromaScales
	}
	if !d.lowDelay {
		d.Stream.VideoDelay = 1
	}
	return d, d.resize()
}

// decodePicture implements [format].
func (d *real) decodePicture(packet *avcodec.Packet) (*shown, error) {
	// The first byte has the number of slices minus one. Then there is an entry of 8 bytes for each slice. The last 4 bytes are the
	// position of the slice.
	const entrySize = 8
	count := int(packet.Data[0]) + 1
	if len(packet.Data)-1 <= entrySize*count {
		return nil, picture.Invalid("number of slices")
	}
	table, data := packet.Data[1:], packet.Data[1+entrySize*count:]
	// start returns the position of a slice. After the last slice, this is the end of the data.
	start := func(i int) int {
		if i >= count {
			return len(data)
		}
		return int(int32(binary.LittleEndian.Uint32(table[entrySize*i+4:])))
	}
	for i := 0; i < count; i++ {
		from, end, next := start(i), start(i+1), start(i+2)
		if from < 0 || from >= len(data) || end <= from || next <= from || max(end, next) > len(data) {
			return nil, picture.Invalid("position of a slice")
		}
		d.r = bitio.NewReader(data[from:max(end, next)])
		d.available, d.total = 8*(end-from), 8*(next-from)
		if err := d.decodePart(packet, len(data)); err != nil {
			return nil, err
		}
		if d.available > 8*(end-from) {
			i++ // The slice also has the data of the subsequent one.
		}
	}
	if !d.isOpen || d.y < d.mbHeight {
		return nil, nil
	}
	d.isOpen = false
	d.repair()
	return d.output(), nil
}

// decodePart decodes a slice. The bitstream is at its start.
//
// Parameters:
//   - packet: the packet.
//   - size: the size of all slices in the packet.
func (d *real) decodePart(packet *avcodec.Packet, size int) error {
	readHeader := d.readFirstHeader
	if d.Stream.ID == avcodec.RV20 {
		readHeader = func() (int, error) { return d.readSecondHeader(size) }
	}
	count, err := readHeader()
	if err != nil {
		return err
	}
	all := d.mbWidth * d.mbHeight
	if d.x >= d.mbWidth || d.y >= d.mbHeight || count > all-(d.y*d.mbWidth+d.x) || size < all/8 {
		return errHeader
	}
	if d.x == 0 && d.y == 0 || !d.isOpen {
		if d.isOpen {
			d.repair()
			d.x, d.y = 0, 0
		}
		if err := d.startPicture(packet); err != nil {
			return err
		}
		d.isOpen = true
	} else if d.current.frame.Picture != d.picture {
		return errHeader
	}
	d.setQuantizer(d.quantizer)
	d.isMeanRead = [3]bool{}
	d.startX, d.startY = d.x, d.y
	first := d.y*d.mbWidth + d.x
	if d.Stream.ID == avcodec.RV20 {
		d.isFirstLine = true
	} else {
		// In RealVideo 1, the prediction can go through the start of a slice.
		d.startX = 0
		d.isFirstLine = d.isFirstLine || d.y == 0
	}
	for d.remaining = count; d.remaining > 0; d.remaining-- {
		d.goTo(d.x, d.y)
		d.startMacroblock()
		result := d.readMacroblock()
		if result == resultError {
			return picture.Invalid("macroblock")
		}
		if d.picture != avutil.PictureB {
			d.storeVector()
		}
		d.reconstruct()
		if d.filters {
			d.filterEdges()
		}
		if d.x++; d.x == d.mbWidth {
			d.x, d.y = 0, d.y+1
		}
		if d.x == d.startX {
			d.isFirstLine = false
		}
		if result == resultEnd {
			break
		}
	}
	d.status.AddSlice(first, d.y*d.mbWidth+d.x-1, false)
	return nil
}

// readMacroblock implements [format].
func (d *real) readMacroblock() result {
	if d.h263.readMacroblock() == resultError {
		return resultError
	}
	result := resultNext
	if left := d.available - d.r.Position(); left >= 0 {
		if d.r.Peek(16)>>max(16-left, 0) == 0 {
			result = resultEnd
		}
	} else if d.r.Position() <= d.total {
		d.available = d.total
	} else {
		result = resultError
	}
	return result
}

// readFirstHeader reads the header of a slice of RealVideo 1. It returns the number of macroblocks in the slice.
func (d *real) readFirstHeader() (int, error) {
	r := &d.r
	r.Skip(1) // The marker.
	if d.picture = avutil.PictureI; r.Flag() {
		d.picture = avutil.PictureP
	}
	if r.Flag() {
		return 0, picture.Unsupported("a frame of two pictures")
	}
	if d.quantizer = int(r.Bits(5)); d.quantizer == 0 {
		return 0, errHeader
	}
	if d.picture == avutil.PictureI && d.usesDeltas {
		for i := range d.lastMean {
			d.lastMean[i] = int(r.Bits(8))
		}
	}
	// Only a picture with more than one slice must have the position.
	mb, count := d.y*d.mbWidth+d.x, d.mbWidth*d.mbHeight
	if r.Peek(12) == 0 || mb != 0 && mb < count {
		d.x, d.y = int(r.Bits(6)), int(r.Bits(6))
		count = int(r.Bits(12))
	} else {
		d.x, d.y = 0, 0
	}
	r.Skip(3)
	return count, nil
}

// readSecondHeader reads the header of a slice of RealVideo 2. It returns the number of macroblocks up to the end of the picture.
//
// Parameters:
//   - size: refer to [real.decodePart].
func (d *real) readSecondHeader(size int) (int, error) {
	r := &d.r
	d.picture = [4]avutil.PictureType{avutil.PictureI, avutil.PictureI, avutil.PictureP, avutil.PictureB}[r.Bits(2)]
	isBoth := d.picture == avutil.PictureB
	if isBoth && (d.lowDelay || d.previous == nil) || r.Flag() {
		return 0, errHeader
	}
	if d.quantizer = int(r.Bits(5)); d.quantizer == 0 {
		return 0, errHeader
	}
	var time int
	if d.minor < 2 {
		time = int(r.Bits(8)) << 7
	} else {
		r.Skip(1) // The filter for the edges. FFmpeg always applies it.
		time = int(r.Bits(13)) << 2
	}
	if err := d.readSize(size); err != nil {
		return 0, err
	}
	mb := d.readPosition()
	d.x, d.y = mb%d.mbWidth, mb/d.mbWidth
	if !d.setTime(time) {
		return 0, errHeader
	}
	d.roundsDown = r.Flag()
	if d.minor < 2 && isBoth {
		r.Skip(5)
	}
	d.advancedIntra, d.lumaMeans, d.chromaMeans = false, &eights, &eights
	if d.picture == avutil.PictureI {
		d.advancedIntra, d.lumaMeans, d.chromaMeans = true, &mpegtables.DoubledScales, &mpegtables.DoubledScales
	}
	d.filters = true
	return d.mbWidth*d.mbHeight - mb, nil
}

// readSize reads the size of a picture of RealVideo 2. The stream has the number of an entry in the extradata.
//
// Parameters:
//   - size: refer to [real.decodePart].
func (d *real) readSize(size int) error {
	extradata := d.Stream.Extradata
	most := extradata[1] & 7
	if most == 0 {
		return nil
	}
	sizeBits := 1
	for most>>sizeBits != 0 {
		sizeBits++
	}
	width, height := d.firstWidth, d.firstHeight
	if i := int(d.r.Bits(sizeBits)); i != 0 {
		if len(extradata) < 8+2*i {
			return picture.Invalid("extradata")
		}
		width, height = 4*int(extradata[6+2*i]), 4*int(extradata[7+2*i])
	}
	if width == d.width && height == d.height {
		return nil
	}
	if avutil.CheckImageSize(width, height) != nil || size < (width+15)/16*((height+15)/16)/8 {
		return picture.Invalid("size")
	}
	// The shape of the picture usually does not change if only one side becomes two times as large.
	aspect := d.Stream.SampleAspect
	if aspect.Num == 0 {
		aspect = avutil.Rational{Num: 1, Den: 1}
	}
	switch {
	case 2*width*d.height == height*d.width:
		d.Stream.SampleAspect = aspect.Mul(avutil.Rational{Num: 2, Den: 1})
	case width*d.height == 2*height*d.width:
		d.Stream.SampleAspect = aspect.Mul(avutil.Rational{Num: 1, Den: 2})
	}
	d.width, d.height, d.isOpen = width, height, false
	if err := d.SetSize(width, height); err != nil {
		return err
	}
	return d.resize()
}

// setTime calculates the distances between the pictures. The result is false if a B-picture is not between its references.
//
// Parameters:
//   - time: the lowest 15 bits of the time.
func (d *real) setTime(time int) bool {
	const period = 1 << 15
	time |= d.time &^ (period - 1)
	if time-d.time > period/2 {
		time -= period
	}
	if time-d.time < -period/2 {
		time += period
	}
	isBoth := d.picture == avutil.PictureB
	if time != d.time {
		d.time = time
		if isBoth {
			d.position = (d.distance - (d.lastTime - time)) & 0xFFFF
		} else {
			d.distance, d.lastTime = (time-d.lastTime)&0xFFFF, time
		}
	}
	return !isBoth || d.distance > d.position && d.position > 0
}

// readRealMean reads the mean value of an intra block of RealVideo 1.
//
// Parameters:
//   - n: the number of the block.
func (d *real) readRealMean(n int) (mean int, ok bool) {
	if !d.usesDeltas || d.picture != avutil.PictureI {
		return d.readUsualMean(n)
	}
	plane := max(n-3, 0)
	if !d.isMeanRead[plane] {
		d.isMeanRead[plane] = true
		return d.lastMean[plane], true
	}
	difference := d.readDifference(plane)
	d.lastMean[plane] = (d.lastMean[plane] + difference) & 0xFF
	return d.lastMean[plane], difference >= 0
}

// readDifference reads the difference between two mean values. The result is negative if the code is damaged.
//
// Parameters:
//   - plane: the number of the plane.
func (d *real) readDifference(plane int) int {
	// One value has a long code. Only the first bits of this code are important.
	const longValue, longCode = 255, 18
	table, prefix, size := realMeans()[0], uint32(0x7F), 7
	if plane > 0 {
		table, prefix, size = realMeans()[1], 0x1FE, 9
	}
	if d.r.Peek(size) == prefix {
		d.r.Skip(longCode)
		return longValue
	}
	return int(d.r.VLC(table))
}

// readRealEscape reads the zeros and the level after the escape code of RealVideo 1. Refer to [readEscape].
//
// Parameters:
//   - r: the bitstream.
func readRealEscape(r *bitio.Reader) (run, level int) {
	run = escapedRun(r.Bits(7))
	if level = int(r.Signed(8)); level == -128 {
		level = int(r.Signed(12))
	}
	return run, level
}
