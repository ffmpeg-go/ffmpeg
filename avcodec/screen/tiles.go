// innoHeim/Rsupport Screen Capture Codec and WinCAM Motion Video decoders
// Copyright (C) 2015 Vittorio Giovara <vittorio.giovara@gmail.com>
// Copyright (c) 2018 Paul B Mahol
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

// Ported to Go from libavcodec/rscc.c and libavcodec/wcmv.c in FFmpeg 9.1.

package screen

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// tile is a part of a picture that a packet replaces. The row with the number zero is the last row of the picture.
type tile struct{ x, y, width, height int }

// tileSize is the size of a tile in a packet, and fewTiles is the largest number of tiles that are not compressed.
const (
	tileSize = 8
	fewTiles = 5
)

// readTiles reads the positions of tiles.
//
// Parameters:
//   - data: four numbers with 16 bits for each tile.
//   - sizeFirst: true if the width comes before the vertical position.
func readTiles(data []byte, sizeFirst bool) []tile {
	tiles := make([]tile, len(data)/tileSize)
	for i := range tiles {
		at := func(j int) int { return int(binary.LittleEndian.Uint16(data[i*tileSize+2*j:])) }
		tiles[i] = tile{at(0), at(1), at(2), at(3)}
		if sizeFirst {
			tiles[i] = tile{at(0), at(2), at(1), at(3)}
		}
	}
	return tiles
}

// fits tells if a tile is in the picture.
//
// Parameters:
//   - width, height: the size of the picture.
func (t tile) fits(width, height int) bool { return t.x+t.width <= width && t.y+t.height <= height }

// countBytes returns the number of bytes in all tiles. The result is false if it is too large for FFmpeg.
//
// Parameters:
//   - tiles: the tiles.
//   - pixelSize: the number of bytes in a pixel.
func countBytes(tiles []tile, pixelSize int) (total int, ok bool) {
	for _, t := range tiles {
		if total += t.width * t.height * pixelSize; total > math.MaxInt32 {
			return 0, false
		}
	}
	return total, true
}

// rsupport decodes the codec of the company Rsupport.
type rsupport struct {
	unpacker
	data    []byte // The pixels of the tiles.
	palette [256]uint32
	changed int // The number of bytes that changed since the first picture. A large number is not exact.
}

// openRsupport makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openRsupport(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	if err := avutil.CheckImageSize(stream.Width, stream.Height); err != nil {
		return nil, err
	}
	r := &rsupport{}
	r.Kept = picture.NewKept(stream)
	r.Stream.PixelFormat, r.pixelSize = avutil.PixelFormatBGR0, 4
	switch r.Tag() {
	case "ISCC":
		r.Stream.PixelFormat = avutil.PixelFormatBGRA
		if len(stream.Extradata) == 4 && stream.Extradata[0]&2 == 0 {
			r.Stream.PixelFormat, r.pixelSize = avutil.PixelFormatBGR24, 3
		}
	case "RSCC":
		var err error
		if r.unpacker, err = newUnpacker(stream, map[int]avutil.PixelFormat{
			8: avutil.PixelFormatPAL8, 16: avutil.PixelFormatRGB555LE, 24: avutil.PixelFormatBGR24, 32: avutil.PixelFormatBGR0,
		}); err != nil {
			return nil, err
		}
	}
	r.data = make([]byte, stream.Width*stream.Height*r.pixelSize)
	return r, nil
}

// ReadPicture implements [picture.Reader].
func (d *rsupport) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const (
		smallest       = 12
		partPercentage = 5 // The user gets the first picture after this part changed.
	)
	r := bitio.NewBytes(packet.Data)
	if r.Left() < smallest {
		return nil, picture.Invalid("size of the packet")
	}
	count := int(r.Little16())
	if count == 0 {
		return nil, nil
	}
	tiles, err := d.readTiles(&r, count)
	if err != nil {
		return nil, err
	}
	pixels, size, err := d.readPixels(&r, tiles)
	if err != nil {
		return nil, err
	}
	f, err := d.Previous()
	if err != nil {
		return nil, err
	}
	for _, t := range tiles {
		width := t.width * d.pixelSize
		for y := range t.height {
			copy(flippedRow(f, t.x*d.pixelSize, t.y+y, width), pixels)
			pixels = pixels[width:]
		}
	}
	if d.pixelSize == 1 {
		picture.UpdatePalette(&d.palette, packet)
		copy(picture.Palette(f), d.palette[:])
	}
	if d.changed < len(d.data) {
		d.changed += size
	}
	if d.changed < len(d.data)*partPercentage/100 {
		return nil, nil
	}
	setKind(f, size == len(d.data))
	return d.Show()
}

// readTiles reads the positions of the tiles in a packet.
//
// Parameters:
//   - r: the packet, after the number of tiles.
//   - count: the number of tiles.
func (d *rsupport) readTiles(r *bitio.Bytes, count int) ([]tile, error) {
	size := count * tileSize
	data := make([]byte, size) // The tiles that are not in the packet are empty, and thus they give an error.
	packed := size
	if count > fewTiles {
		if count < 32 {
			packed = int(r.Byte())
		} else {
			packed = int(r.Little16())
		}
	}
	if packed == size {
		r.Read(data)
	} else {
		if r.Left() < packed {
			return nil, picture.Invalid("size of the packet")
		}
		if _, err := d.stream.Whole(data, r.Next(packed)); err != nil {
			return nil, err
		}
	}
	tiles := readTiles(data, true)
	for _, t := range tiles {
		if t.width == 0 || t.height == 0 || !t.fits(d.Stream.Width, d.Stream.Height) {
			return nil, picture.Invalid("position of a tile")
		}
	}
	return tiles, nil
}

// readPixels reads the pixels of all tiles.
//
// Parameters:
//   - r: the packet, after the positions of the tiles.
//   - tiles: the tiles.
//
// The result size is the number of bytes in the packet after the decompression. The other pixels are zero.
func (d *rsupport) readPixels(r *bitio.Bytes, tiles []tile) (pixels []byte, size int, err error) {
	size, ok := countBytes(tiles, d.pixelSize)
	if !ok {
		return nil, 0, picture.Invalid("size of the tiles")
	}
	packed := 0
	switch {
	case size < 1<<8:
		packed = int(r.Byte())
	case size < 1<<16:
		packed = int(r.Little16())
	case size < 1<<24:
		packed = int(r.Little24())
	default:
		packed = int(r.Little32())
	}
	if r.Left() < packed || packed != size && size > len(d.data) {
		return nil, 0, picture.Invalid("size of the pixels")
	}
	if packed == size {
		return r.Next(size), size, nil
	}
	n, err := d.stream.Whole(d.data, r.Next(packed))
	if err != nil {
		return nil, 0, err
	}
	if n < size {
		clear(d.data[n:size])
		return d.data[:size], n, nil
	}
	return d.data[:size], size, nil
}

// winCAM decodes the codec of the program WinCAM.
type winCAM struct {
	unpacker
	data  [math.MaxUint16 * tileSize]byte // The positions of the tiles.
	shown bool                            // The user has a picture.
}

// openWinCAM makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openWinCAM(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	u, err := newUnpacker(stream, map[int]avutil.PixelFormat{
		16: avutil.PixelFormatRGB565LE, 24: avutil.PixelFormatBGR24, 32: avutil.PixelFormatBGRA,
	})
	if err != nil {
		return nil, err
	}
	return &winCAM{unpacker: u}, nil
}

// ReadPicture implements [picture.Reader].
func (w *winCAM) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	f, err := w.Previous()
	if err != nil {
		return nil, err
	}
	r := bitio.NewBytes(packet.Data)
	tiles, err := w.readTiles(&r, int(r.Little16()))
	if err != nil {
		return nil, err
	}
	if !w.shown {
		w.fillBlack(f)
	}
	w.stream.Reset(0)
	src := r.Rest()
	for _, t := range tiles {
		if !t.fits(f.Width, f.Height) {
			return nil, picture.Invalid("position of a tile")
		}
		for y := range t.height {
			_, n, err := w.stream.Continue(flippedRow(f, t.x*w.pixelSize, t.y+y, t.width*w.pixelSize), src)
			if err != nil {
				return nil, err
			}
			src = src[n:]
		}
	}
	setKind(f, len(tiles) == 1 && tiles[0] == tile{0, 0, f.Width, f.Height})
	w.shown = true
	return w.Show()
}

// readTiles reads the positions of the tiles and the size of their pixels.
//
// Parameters:
//   - r: the packet, after the number of tiles.
//   - count: the number of tiles.
func (w *winCAM) readTiles(r *bitio.Bytes, count int) ([]tile, error) {
	size := count * tileSize
	data := w.data[:size]
	switch {
	case count > fewTiles:
		packed := int(readSize(r, size))
		if packed > r.Left() {
			return nil, picture.Invalid("size of the packet")
		}
		if _, err := w.stream.Whole(w.data[:], r.Next(packed)); err != nil {
			return nil, err
		}
	case r.Left() < size:
		return nil, picture.Invalid("size of the packet")
	default:
		data = r.Next(size)
	}
	tiles := readTiles(data, false)
	total, ok := countBytes(tiles, w.pixelSize)
	if !ok {
		return nil, picture.Invalid("size of the tiles")
	}
	if count > 0 {
		readSize(r, total) // The decoder does not use the size of the compressed pixels.
	}
	return tiles, nil
}

// readSize reads the size of compressed data.
//
// Parameters:
//   - r: the packet.
//   - unpacked: the size without compression, which gives the number of bytes to read.
func readSize(r *bitio.Bytes, unpacked int) uint32 {
	switch {
	case unpacked >= math.MaxUint16:
		return r.Little24()
	case unpacked >= math.MaxUint8:
		return uint32(r.Little16())
	}
	return uint32(r.Byte())
}

// fillBlack makes all pixels black and opaque.
//
// Parameters:
//   - f: the picture.
func (w *winCAM) fillBlack(f *avutil.Frame) {
	clear(f.Data[0])
	if f.PixelFormat == avutil.PixelFormatBGRA {
		picture.Repeat(f.Data[0], []byte{0, 0, 0, 255})
	}
}
