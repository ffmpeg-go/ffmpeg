// Decoder for Sorenson Video 3
// Copyright (c) 2003 The FFmpeg Project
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

// Ported to Go from libavcodec/svq3.c in FFmpeg 9.1.

// Package svq3 has the decoder for Sorenson Video 3 (SVQ3). The codec is almost the same as an early draft of H.264.
package svq3

import (
	"bytes"
	"encoding/binary"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/inflate"
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "svq3", LongName: "Sorenson Vector Quantizer 3 / Sorenson Video 3 / SVQ3", ID: "svq3", Type: avcodec.Video,
		},
		New: open,
	})
}

// shown is a picture with the information that subsequent pictures use.
type shown struct {
	picture.Timed
	kinds   []int8      // The type of the motion of each macroblock, or noMotion.
	vectors [2][]vector // The motion vectors of the blocks with 4x4 pixels, forward and backward.
}

// noMotion is the type of a macroblock for which a B-picture does not calculate motion vectors.
const noMotion = -1

// decoder decodes a stream.
type decoder struct {
	picture.Base
	stream   bitio.Reader // The slices of the packet that remain.
	r        bitio.Reader // The current slice.
	spare    []byte       // Memory for blocks that are partially outside of the reference.
	mask     uint32       // The simple encryption of the slices if the stream has a watermark.
	pictures [3]shown

	// The pictures: the current one, and the references before and after it.
	current, last, next *shown

	mbWidth, mbHeight int
	hasHalf, hasThird bool // The motion vectors can have halves and thirds of a pixel.
	lowDelay          bool // The stream does not have B-pictures.
	hasWatermark      bool

	// These are from the header of a slice.
	picture, slicePicture avutil.PictureType
	number                int // The number of the picture. It has 8 bits.
	quantizer             int
	changesQuantizer      bool // The macroblocks can change the quantizer.

	lastNumber int // The number of the last picture that is not a B-picture.
	distance   int // The distance between the two references.
	position   int // The distance from the first reference to the B-picture.

	macroblock
	modes [][8]int8 // The prediction modes at the edges of each macroblock. Refer to [decoder.saveModes].
}

// open makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func open(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: picture.NewBase(stream), hasHalf: true, hasThird: true}
	d.Stream.PixelFormat = avutil.PixelFormatYUVJ420P
	d.Stream.Color.Range = avutil.RangeFull
	if at := bytes.Index(stream.Extradata, []byte("SEQH")); at >= 0 && at+8 < len(stream.Extradata) {
		if err := d.readSequence(stream.Extradata[at+4:]); err != nil {
			return nil, err
		}
	}
	d.mbWidth, d.mbHeight = (d.Stream.Width+15)/16, (d.Stream.Height+15)/16
	count := d.mbWidth * d.mbHeight
	d.modes = make([][8]int8, count)
	for i := range d.pictures {
		p := &d.pictures[i]
		p.kinds, p.vectors = make([]int8, count), [2][]vector{make([]vector, 16*count), make([]vector, 16*count)}
	}
	d.current, d.last, d.next = &d.pictures[0], &d.pictures[1], &d.pictures[2]
	return d, nil
}

// readSequence reads the header of the stream.
//
// Parameters:
//   - data: the header, which starts with its size.
func (d *decoder) readSequence(data []byte) error {
	size := binary.BigEndian.Uint32(data)
	if data = data[4:]; uint64(size) > uint64(len(data)) {
		return picture.Invalid("size of the header")
	}
	data = data[:size]
	r := bitio.NewReader(data)
	dimensions := [...][2]int{{160, 120}, {128, 96}, {176, 144}, {352, 288}, {704, 576}, {240, 180}, {320, 240}, {}}[r.Bits(3)]
	if dimensions[0] == 0 {
		dimensions = [2]int{int(r.Bits(12)), int(r.Bits(12))}
	}
	if err := d.SetSize(dimensions[0], dimensions[1]); err != nil {
		return err
	}
	d.hasHalf, d.hasThird = r.Flag(), r.Flag()
	r.Skip(4)
	d.lowDelay = r.Flag()
	if !d.lowDelay {
		d.Stream.VideoDelay = 1
	}
	r.Skip(1)
	if !skipExtension(&r) {
		return picture.Invalid("size of the header")
	}
	if d.hasWatermark = r.Flag(); d.hasWatermark {
		return d.readWatermark(r, data)
	}
	return nil
}

// skipExtension ignores bytes. A bit before each byte tells that there is one. The result is false if the data is too short.
//
// Parameters:
//   - r: the data.
func skipExtension(r *bitio.Reader) bool {
	for r.Left() > 0 {
		if !r.Flag() {
			return true
		}
		r.Skip(8)
	}
	return false
}

// readWatermark reads the picture of a watermark. Its checksum is the key of the encryption.
//
// Parameters:
//   - r: the data before the watermark.
//   - data: all bytes of the header.
func (d *decoder) readWatermark(r bitio.Reader, data []byte) error {
	const largest = 1 << 26 // The number of bytes for the largest size of a picture in this codec.
	width, height := uint64(r.Interleaved()), uint64(r.Interleaved())
	r.Interleaved()
	r.Skip(8 + 2)
	r.Interleaved()
	if height == 0 || r.Left() <= 0 || width*4 > largest/height {
		return picture.Invalid("size of the watermark")
	}
	pixels := make([]byte, width*height*4)
	var decoder inflate.Decoder
	decoder.Reset(inflate.Zlib)
	written, err := decoder.Whole(pixels, r.Rest())
	if err != nil {
		return picture.Invalid("watermark")
	}
	key := crc.CCITT16.Update(0, pixels[:written])
	d.mask = key<<16 | key
	return nil
}

// Close implements [avcodec.Closer].
func (d *decoder) Close() {
	for i := range d.pictures {
		d.pictures[i].Set(nil, nil)
	}
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		if d.lowDelay {
			return nil
		}
		defer d.next.Set(nil, nil)
		return d.Show(&d.next.Timed, avutil.NoTimestamp, emit)
	}
	if len(packet.Data) == 0 {
		return nil
	}
	if err := d.decodePicture(packet); err != nil {
		return err
	}
	output := d.current
	if d.picture != avutil.PictureB {
		if !d.lowDelay {
			output = d.last
		}
		d.current, d.next = d.next, d.current
	}
	return d.Show(&output.Timed, packet.DTS, emit)
}

// decodePicture decodes the picture of a packet.
//
// Parameters:
//   - packet: the packet.
func (d *decoder) decodePicture(packet *avcodec.Packet) error {
	d.x, d.y = 0, 0
	d.stream = bitio.NewReader(packet.Data)
	if err := d.startSlice(); err != nil {
		return err
	}
	if len(packet.Data) < d.mbWidth*d.mbHeight/8 {
		return picture.Invalid("size of the packet")
	}
	d.picture = d.slicePicture
	if d.picture != avutil.PictureB {
		d.last, d.next = d.next, d.last
	}
	if err := d.startPicture(packet); err != nil {
		return err
	}
	for d.y = range d.mbHeight {
		for d.x = range d.mbWidth {
			if d.r.Left() <= 7 && (d.r.Position()&7 == 0 || d.r.Peek(d.r.Left()&7) == 0) {
				if err := d.startSlice(); err != nil {
					return err
				}
			}
			if err := d.decodeMacroblock(); err != nil {
				return err
			}
		}
	}
	if d.r.Position() > 8*len(packet.Data) {
		return picture.Invalid("size of a slice")
	}
	return nil
}

// startPicture prepares the pictures and the numbers after the header of the first slice.
//
// Parameters:
//   - packet: the packet.
func (d *decoder) startPicture(packet *avcodec.Packet) error {
	f, err := d.newFrame()
	if err != nil {
		return err
	}
	f.Picture, f.Key = d.picture, d.picture == avutil.PictureI
	d.current.Set(f, packet)
	if d.picture != avutil.PictureI {
		if err := d.replaceMissing(d.last, packet); err != nil {
			return err
		}
	}
	if d.picture == avutil.PictureB {
		if err := d.replaceMissing(d.next, packet); err != nil {
			return err
		}
		if d.position = (d.number - d.lastNumber + d.distance) & 0xff; d.position == 0 || d.position >= d.distance {
			return picture.Invalid("number of a B-picture")
		}
		return nil
	}
	d.distance, d.lastNumber = (d.number-d.lastNumber)&0xff, d.number
	return nil
}

// newFrame returns a frame.
func (d *decoder) newFrame() (*avutil.Frame, error) {
	f, err := d.NewBlockFrame(d.Stream.Width, d.Stream.Height)
	if err == nil && len(d.spare) < spareRows*f.Linesize[0] {
		d.spare = make([]byte, spareRows*f.Linesize[0])
	}
	return f, err
}

// replaceMissing makes a black picture if there is no reference.
//
// Parameters:
//   - p: the reference.
//   - packet: the current packet.
func (d *decoder) replaceMissing(p *shown, packet *avcodec.Packet) error {
	if p.Frame != nil {
		return nil
	}
	f, err := d.newFrame()
	if err != nil {
		return err
	}
	for plane := 1; plane < 3; plane++ {
		// FFmpeg rounds the number of rows down, and thus the last row can have the value zero.
		rows := f.Data[plane][:d.Stream.Height/2*f.Linesize[plane]]
		for i := range rows {
			rows[i] = 128
		}
	}
	p.Set(f, packet)
	return nil
}

// plane returns a plane of a reference.
//
// Parameters:
//   - p: the reference.
//   - i: the number of the plane.
func (d *decoder) plane(p *shown, i int) blocks.Plane {
	shift := min(i, 1)
	return blocks.Plane{
		Pix: p.Frame.Data[i], Stride: p.Frame.Linesize[i], Width: 16 * d.mbWidth >> shift, Height: 16 * d.mbHeight >> shift,
	}
}

// startSlice reads the header of the next slice.
func (d *decoder) startSlice() error {
	header := d.stream.Bits(8)
	kind, sizeOfLength := header&0x9f, int(header>>5&3)
	if kind != 1 && kind != 2 || sizeOfLength == 0 {
		return picture.Unsupported("header of a slice")
	}
	length := int(d.stream.Peek(8 * sizeOfLength))
	d.stream.Skip(8)
	stored := length + sizeOfLength - 1
	if stored*8 > d.stream.Left() {
		return picture.Invalid("size of a slice")
	}
	// The last bytes replace the remaining bytes of the length.
	const key = 4 // The size of the part with the encryption.
	data := make([]byte, max(stored, 1+key))
	copy(data, d.stream.Rest()[:stored])
	copy(data[:sizeOfLength-1], data[length:])
	if d.mask != 0 {
		binary.LittleEndian.PutUint32(data[1:], binary.LittleEndian.Uint32(data[1:])^d.mask)
	}
	d.r = bitio.NewReader(data[:length])
	d.stream.Skip(stored * 8)

	number := d.r.Interleaved()
	if number >= 3 {
		return picture.Invalid("type of a slice")
	}
	d.slicePicture = [3]avutil.PictureType{avutil.PictureP, avutil.PictureB, avutil.PictureI}[number]
	if count := d.mbWidth * d.mbHeight; kind == 2 {
		d.r.Skip(max(bits.Len(uint(count-1)), 6)) // The position of the first macroblock.
	} else if d.r.Flag() {
		return picture.Unsupported("encryption")
	}
	d.number, d.quantizer, d.changesQuantizer = int(d.r.Bits(8)), int(d.r.Bits(5)), d.r.Flag()
	d.r.Skip(4)
	if d.hasWatermark {
		d.r.Skip(1)
	}
	if !skipExtension(&d.r) {
		return picture.Invalid("size of a slice")
	}
	d.forgetNeighbors()
	return nil
}
