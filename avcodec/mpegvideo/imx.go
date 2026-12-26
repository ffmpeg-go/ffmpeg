// Bitstream filter imxdump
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

// Ported to Go from libavcodec/bsf/imx_dump_header.c in FFmpeg 9.1.

package mpegvideo

import (
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "imxdump", Codecs: []avcodec.ID{avcodec.MPEG2Video},
		New: func(*avcodec.BitstreamFormat, *avutil.Options) (avcodec.BitstreamFilter, error) {
			return avcodec.PacketFilter(addKey), nil
		},
	})
}

// addKey adds the key and the size that a picture has in an MXF file. QuickTime needs them for the codec IMX.
//
// Parameters:
//   - p: the packet.
func addKey(p *avcodec.Packet) error {
	const (
		key       = "\x06\x0E\x2B\x34\x01\x02\x01\x01\x0D\x01\x03\x01\x05\x01\x01\x00"
		sizeBytes = "\x83" // The size has 3 bytes.
		mostSize  = 1<<24 - 1
	)
	size := len(p.Data)
	if size > mostSize {
		return fmt.Errorf("the picture has %d bytes, but the header permits only %d: %w", size, mostSize, avutil.ErrInvalidData)
	}
	p.SetBuffer(nil, slices.Concat([]byte(key+sizeBytes), []byte{byte(size >> 16), byte(size >> 8), byte(size)}, p.Data))
	return nil
}
