// Raw pictures in packets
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

// Ported to Go from libavformat/rawutils.c in FFmpeg 9.1.

package avformat

import (
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// PaletteSize is the number of bytes of a palette in a packet. The palette has 256 colors.
const PaletteSize = 4 * 256

// AlignRows changes the size of the rows of a raw picture. If a palette follows the picture, the function removes it from the
// packet.
//
// Parameters:
//   - p: the packet with the picture.
//   - format: the format of the stream.
//   - unit: the number of bits. The size of a row becomes a multiple of this number.
//
// The result is the palette, or nil if the picture has none.
func AlignRows(p *avcodec.Packet, format *avcodec.Parameters, unit int64) (palette []byte, err error) {
	bits, width, height := int64(format.BitsPerCodedSample), int64(format.Width), int64(format.Height)
	if bits == 15 {
		bits = 16
	}
	stride := (width*bits + unit - 1) / unit * unit / 8
	if height <= 0 || stride <= 0 || stride > math.MaxInt32/height {
		return nil, errors.New("the size of the raw video is not correct")
	}
	size, wanted := int64(len(p.Data)), stride*height
	if packed := (width*bits + 7) / 8 * height; bits == 8 && size == packed+PaletteSize && size != wanted {
		size, palette = packed, p.Data[packed:]
	}
	old := size / height
	if int64(len(p.Data)) != wanted && size == old*height {
		rows := make([]byte, wanted)
		for y := range height {
			copy(rows[y*stride:(y+1)*stride], p.Data[y*old:(y+1)*old])
		}
		p.SetBuffer(nil, rows)
	}
	return palette, nil
}

// PacketPalette returns the palette of a packet, or nil if there is none.
//
// Parameters:
//   - p: the packet.
//   - after: the palette after the picture, from [AlignRows]. The palette in the side data has priority.
func PacketPalette(p *avcodec.Packet, after []byte) ([]byte, error) {
	palette := p.SideData.Get(avcodec.SidePalette)
	if palette == nil {
		return after, nil
	}
	if len(palette) != PaletteSize {
		return nil, fmt.Errorf("the size of the palette is not correct: %w", avutil.ErrInvalidData)
	}
	return palette, nil
}
