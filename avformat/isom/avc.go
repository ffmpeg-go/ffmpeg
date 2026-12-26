// Configuration of H.264 in MP4 and Matroska files
// Copyright (c) 2006 Baptiste Coudurier <baptiste.coudurier@smartjog.com>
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

// Ported to Go from libavformat/avc.c in FFmpeg 9.1.

package isom

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the types of the NAL units in the configuration of H.264.
const (
	avcSPS          = 7
	avcPPS          = 8
	avcSPSExtension = 13
)

// parameterSets contains the NAL units of one type. Each unit has its size before it.
type parameterSets struct {
	data  []byte
	count int
}

// add adds a unit.
//
// Parameters:
//   - unit: the unit.
//   - most: the largest permitted number of units.
func (s *parameterSets) add(unit []byte, most int) error {
	if s.count++; s.count > most || len(unit) > math.MaxUint16 {
		return fmt.Errorf("the extradata has too many or too large parameter sets: %w", avutil.ErrInvalidData)
	}
	s.data = append(binary.BigEndian.AppendUint16(s.data, uint16(len(unit))), unit...)
	return nil
}

// AppendAVC writes the contents of an avcC box at the end of a buffer.
//
// Parameters:
//   - dst: the buffer.
//   - extradata: the NAL units with start codes, or the contents of a box. The function copies such contents as they are.
func AppendAVC(dst, extradata []byte) ([]byte, error) {
	incorrect := fmt.Errorf("the H.264 configuration is not correct: %w", avutil.ErrInvalidData)
	if len(extradata) <= 6 {
		return dst, incorrect
	}
	if !nal.HasStartCode(extradata) {
		return append(dst, extradata...), nil
	}
	var sps, pps, extensions parameterSets
	var err error
	for unit := range nal.Units(extradata) {
		if len(unit) == 0 {
			continue
		}
		switch unit[0] & 0x1F {
		case avcSPS:
			err = sps.add(unit, 31)
		case avcPPS:
			err = pps.add(unit, 255)
		case avcSPSExtension:
			err = extensions.add(unit, 255)
		}
		if err != nil {
			return dst, err
		}
	}
	if len(sps.data) < 6 || pps.count == 0 {
		return dst, incorrect
	}
	profile := sps.data[3]
	dst = append(dst, 1, profile, sps.data[4], sps.data[5]) // The version, the profile, its limits, and the level.
	dst = append(dst, 0xFC|3)                               // The size of a unit has 4 bytes.
	dst = append(dst, 0xE0|byte(sps.count))
	dst = append(dst, sps.data...)
	dst = append(dst, byte(pps.count))
	dst = append(dst, pps.data...)
	if profile == 66 || profile == 77 || profile == 88 {
		return dst, nil
	}
	chroma, luma, chromaDepth := avcFormat(sps.data[3:])
	dst = append(dst, 0xFC|chroma, 0xF8|luma, 0xF8|chromaDepth, byte(extensions.count))
	return append(dst, extensions.data...), nil
}

// avcFormat reads the format of the chroma planes, and the numbers of bits in the luma and chroma samples minus 8.
//
// Parameters:
//   - sps: a sequence parameter set without the header of its NAL unit.
func avcFormat(sps []byte) (chroma, lumaDepth, chromaDepth byte) {
	r := bitio.NewReader(nal.Payload(sps, 0))
	profile := r.Bits(8)
	r.Skip(16) // The limits and the level.
	r.UE()     // The number of the parameter set.
	switch profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134:
		if chroma = byte(r.UE()); chroma == 3 {
			r.Skip(1)
		}
		return chroma, byte(r.UE()), byte(r.UE())
	}
	return 1, 0, 0
}
