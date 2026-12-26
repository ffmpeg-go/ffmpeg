// Bitstream filters for the subtitles in MOV and MP4 files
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

// Ported to Go from libavcodec/bsf/movsub.c in FFmpeg 9.1.

package bsf

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	registerSimple("text2movsub", func(p *avcodec.Packet) error {
		if len(p.Data) > math.MaxUint16 {
			return fmt.Errorf("the text has %d bytes, but the format permits only %d: %w", len(p.Data), math.MaxUint16, avutil.ErrInvalidData)
		}
		size := uint16(len(p.Data))
		p.SetBuffer(nil, append(binary.BigEndian.AppendUint16(make([]byte, 0, len(p.Data)+2), size), p.Data...))
		return nil
	})
	registerSimple("mov2textsub", func(p *avcodec.Packet) error {
		if len(p.Data) < 2 {
			return fmt.Errorf("the subtitle does not contain the size of its text: %w", avutil.ErrInvalidData)
		}
		size := int(binary.BigEndian.Uint16(p.Data))
		// Styles can follow the text.
		p.Data = p.Data[2:min(2+size, len(p.Data))]
		return nil
	})
}
