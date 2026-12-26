// YUY2 Lossless Codec decoder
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

// Ported to Go from libavcodec/ylc.c in FFmpeg 9.1.

package capture

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/losslessvideo"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// ylcPairs is the number of symbols for two pixels with small differences.
const ylcPairs = 225

// ylc decodes the YUY2 Lossless Codec. All pictures are independent. The code of two pixels is one symbol, or four differences.
type ylc struct {
	picture.Base
	words []byte
	pairs [ylcPairs][4]byte // The differences of two pixels for each symbol.
}

// openYLC makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openYLC(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	d := &ylc{Base: picture.NewBase(stream)}
	d.Stream.PixelFormat = avutil.PixelFormatYUYV422
	for i := range d.pairs {
		first := i/45 - 2
		// The second luma value has the first one as its prediction.
		d.pairs[i] = [4]byte{byte(first), byte(i/15%3 - 1), byte(first + i/3%5 - 2), byte(i%3 - 1)}
	}
	return d, nil
}

// ReadPicture implements [picture.Reader].
func (d *ylc) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const headerSize = 16
	data := packet.Data
	header := bitio.NewBytes(data)
	if len(data) <= headerSize || string(header.Next(4)) != "YLC0" || header.Little32() != 0 {
		return nil, picture.Invalid("header")
	}
	tables, codes := int(header.Little32()), int(header.Little32())
	if tables < headerSize || tables >= codes || codes >= len(data) {
		return nil, picture.Invalid("header")
	}
	tree, err := d.readTables(data[tables:codes])
	if err != nil {
		return nil, err
	}
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	data = data[codes:]
	d.words = append(losslessvideo.SwapWords(d.words, data)[:len(data)&^3], data[len(data)&^3:]...)
	if err := d.readDifferences(f, bitio.NewReader(d.words), &tree); err != nil {
		f.Release()
		return nil, err
	}
	addYLC(f)
	return f, nil
}

// readTables reads the tables with the number of times that each symbol occurs. The first one is for two pixels, and the other
// ones are for the components.
//
// Parameters:
//   - data: the tables.
func (d *ylc) readTables(data []byte) (tables [4]*bitio.VLC, err error) {
	const longest = 31
	d.words = losslessvideo.SwapWords(d.words, append(data[:len(data):len(data)], 0, 0, 0))
	r := bitio.NewReader(d.words)
	for i := range tables {
		counts := make([]uint32, 256, 512)
		for j := range counts {
			n := 0
			for n < longest && !r.Flag() {
				n++
			}
			counts[j] = 1<<n - 1 + r.Bits(n)
		}
		if tables[i], err = newCodes(counts, nil); err != nil {
			return tables, picture.Invalid("table")
		}
	}
	return tables, nil
}

// readDifferences reads the difference of each value to its prediction.
//
// Parameters:
//   - f: gets the differences.
//   - r: the bitstream.
//   - tables: the codes. Refer to [ylc.readTables].
func (d *ylc) readDifferences(f *avutil.Frame, r bitio.Reader, tables *[4]*bitio.VLC) error {
	const pixels = 4 // The number of bytes of two pixels.
	size := 2 * f.Width
	for y := 0; y < f.Height; y++ {
		row := picture.Row(f, 0, y)
		for x := 0; x < size && y < f.Height; {
			if r.Left() <= 0 {
				return picture.Invalid("size of the packet")
			}
			if !r.Flag() {
				first, u, second, v := r.VLC(tables[1]), r.VLC(tables[2]), r.VLC(tables[1]), r.VLC(tables[3])
				if first < 0 || u < 0 || second < 0 || v < 0 {
					return picture.Invalid("code")
				}
				dst := row[x:][:pixels]
				dst[0], dst[1], dst[2], dst[3] = byte(first), byte(u), byte(first+second), byte(v)
				x += pixels
				continue
			}
			symbol := int(r.VLC(tables[0]))
			if symbol < 0 {
				return picture.Invalid("code")
			}
			if symbol < ylcPairs {
				copy(row[x:], d.pairs[symbol][:])
				x += pixels
				continue
			}
			// The other symbols are a number of pixels without a difference, which can also be in the next rows.
			x += (symbol - ylcPairs + 2) * pixels
			if x >= size {
				y += x / size
				x %= size
				if y < f.Height {
					row = picture.Row(f, 0, y)
				}
			}
		}
	}
	return nil
}

// addYLC adds the predictions to the differences. The prediction is the value above plus the sum of all differences before it.
//
// Parameters:
//   - f: the frame with the differences.
func addYLC(f *avutil.Frame) {
	const pixels = 4
	size := (2*f.Width + pixels - 1) &^ (pixels - 1)
	above := make([]byte, size)
	for i := range above {
		above[i] = gray
	}
	var luma, u, v byte
	for y := range f.Height {
		row := picture.Row(f, 0, y)[:size]
		for x := 0; x < size; x += pixels {
			dst, up := row[x:x+pixels:x+pixels], above[x:x+pixels:x+pixels]
			dst[0] += up[0] + luma
			luma += dst[2]
			u += dst[1]
			v += dst[3]
			dst[1], dst[2], dst[3] = up[1]+u, up[2]+luma, up[3]+v
		}
		above = row
	}
}
