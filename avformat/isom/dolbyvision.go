// Dolby Vision configuration records
// Copyright (c) 2020 Vacing Fang <vacingfang@tencent.com>
// Copyright (c) 2021 quietvoid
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

// Ported to Go from libavformat/dovi_isom.c in FFmpeg 9.1.

package isom

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// DolbyVisionSize is the number of bytes in a Dolby Vision configuration record.
const DolbyVisionSize = 24

// ParseDolbyVision reads the contents of a dvcC, dvvC or dvwC box.
//
// Parameters:
//   - data: the contents. The byte with the format of the base layer can be missing.
func ParseDolbyVision(data []byte) (v avcodec.DolbyVision, err error) {
	if len(data) < 4 {
		return v, fmt.Errorf("the Dolby Vision configuration is too short: %w", avutil.ErrInvalidData)
	}
	r := bitio.NewReader(data)
	// The program reads the fields in the order of the record. Zeros replace the missing last byte.
	field := func(bits int) uint8 { return uint8(r.Bits(bits)) }
	v.Major, v.Minor = field(8), field(8)
	v.Profile, v.Level = field(7), field(6)
	v.HasRPU, v.HasEnhancement, v.HasBase = field(1), field(1), field(1)
	if len(data) > 4 {
		v.Compatibility, v.MetadataPacking = field(4), field(2)
	}
	return v, nil
}

// AppendDolbyVision writes the contents of a dvcC, dvvC or dvwC box at the end of a buffer.
//
// Parameters:
//   - dst: the buffer.
//   - v: the configuration.
func AppendDolbyVision(dst []byte, v avcodec.DolbyVision) []byte {
	// flag writes one bit.
	flag := func(value uint8) uint8 { return min(value, 1) }
	w := bitio.NewWriter(make([]byte, 0, DolbyVisionSize))
	w.Bits(8, uint32(v.Major))
	w.Bits(8, uint32(v.Minor))
	w.Bits(7, uint32(v.Profile&0x7F))
	w.Bits(6, uint32(v.Level&0x3F))
	w.Bits(3, uint32(flag(v.HasRPU)<<2|flag(v.HasEnhancement)<<1|flag(v.HasBase)))
	w.Bits(4, uint32(v.Compatibility&0xF))
	w.Bits(2, uint32(v.MetadataPacking&3))
	record := make([]byte, DolbyVisionSize) // The other bytes are zero.
	copy(record, w.Bytes())
	return append(dst, record...)
}

// DolbyVisionBox returns the name of the box for a configuration.
//
// Parameters:
//   - profile: the profile in the configuration.
func DolbyVisionBox(profile uint8) string {
	switch {
	case profile > 10:
		return "dvwC"
	case profile > 7:
		return "dvvC"
	}
	return "dvcC"
}
