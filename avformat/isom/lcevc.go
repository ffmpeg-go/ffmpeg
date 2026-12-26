// Configuration record of LCEVC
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

// Ported to Go from libavformat/lcevc.c in FFmpeg 9.1.

package isom

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec/lcevc"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// LCEVCFormat is the format of an LCEVC stream.
type LCEVCFormat struct {
	Profile, Level, Sublevel       byte
	HasPlanes, HasFields, IsBottom bool // The flags processed_planes_type_flag, picture_type_bit_flag and field_type_bit_flag.
	lcevc.Global
}

// lcevcRecord is the contents of a configuration record.
type lcevcRecord struct {
	LCEVCFormat
	arrays [2]unitArray // The units of key frames and of other frames.
}

// ParseLCEVC returns the format of an LCEVC stream. The fields that are not known are zero.
//
// Parameters:
//   - extradata: a record, or units with start codes.
func ParseLCEVC(extradata []byte) LCEVCFormat {
	const recordSize = 13
	if len(extradata) >= recordSize && extradata[0] == 1 {
		return LCEVCFormat{Profile: extradata[1], Level: extradata[2]} // The record does not contain the flags.
	}
	var l lcevcRecord
	for unit := range unitsWithHeader(extradata) {
		if kind, ok := nal.LCEVC.Type(unit); ok && (kind == nal.LCEVCKeySlice || kind == nal.LCEVCSlice) {
			if _, err := l.parse(unit); err != nil {
				break
			}
		}
	}
	return l.LCEVCFormat
}

// AppendLCEVC adds the configuration record lvcC of an LCEVC stream to a slice.
//
// Parameters:
//   - dst: the function appends the record to this slice.
//   - extradata: a record, or units with start codes.
func AppendLCEVC(dst, extradata []byte) ([]byte, error) {
	if len(extradata) <= 6 {
		return dst, configurationError("LCEVC")
	}
	if !nal.HasStartCode(extradata) {
		return append(dst, extradata...), nil
	}
	l := lcevcRecord{arrays: [2]unitArray{{kind: nal.LCEVCKeySlice}, {kind: nal.LCEVCSlice}}}
	for unit := range unitsWithHeader(extradata) {
		kind, ok := nal.LCEVC.Type(unit)
		for i := range l.arrays {
			if a := &l.arrays[i]; ok && kind == a.kind {
				shorter, err := l.parse(unit)
				if err == nil {
					err = a.add(shorter)
				}
				if err != nil {
					return dst, err
				}
			}
		}
	}
	if len(l.arrays[0].units)+len(l.arrays[1].units) == 0 {
		return dst, configurationError("LCEVC")
	}
	return l.appendTo(dst), nil
}

// parse reads the format from a unit. The result is the unit with only the blocks that a record needs.
//
// Parameters:
//   - unit: the unit.
func (l *lcevcRecord) parse(unit []byte) ([]byte, error) {
	blocks, err := lcevc.Blocks(nal.Payload(unit, lcevc.HeaderSize)[lcevc.HeaderSize:])
	hasSequence, hasGlobal := false, false
	shorter, rest := append([]byte(nil), unit[:lcevc.HeaderSize]...), unit[lcevc.HeaderSize:]
	for _, block := range blocks {
		if hasSequence && hasGlobal {
			break
		}
		// The size of the block does not include the bytes that prevent a start code.
		size := nal.RawLength(rest, block.Size)
		r := bitio.NewReader(block.Data)
		keep := false
		switch block.Kind {
		case lcevc.SequenceConfig:
			if keep = !hasSequence; keep {
				l.Profile, l.Level, l.Sublevel = byte(r.Bits(4)), byte(r.Bits(4)), byte(r.Bits(2))
				hasSequence = true
			}
		case lcevc.GlobalConfig:
			if !hasGlobal {
				l.HasPlanes = r.Peek(1) != 0
				l.Global = lcevc.ParseGlobal(&r)
				keep = l.Width != 0 && l.Height != 0
				hasGlobal = keep
			}
		case lcevc.PictureConfig:
			hasEnhancement := r.Bits(1) == 0
			r.Skip(4)
			l.HasFields = r.Bits(1) != 0
			r.Skip(2)
			if hasEnhancement {
				r.Skip(16)
			}
			l.IsBottom = l.HasFields && r.Bits(1) != 0
		case lcevc.AdditionalInfo:
			keep = true
		}
		if keep {
			shorter = append(shorter, rest[:size]...)
		}
		rest = rest[size:]
	}
	if !hasSequence || !hasGlobal {
		if err == nil {
			err = configurationError("LCEVC")
		}
		return nil, err
	}
	return append(shorter, 0x80), nil // The end of the unit.
}

// appendTo writes the record.
//
// Parameters:
//   - dst: the function appends the record to this slice.
func (l *lcevcRecord) appendTo(dst []byte) []byte {
	depth := byte(l.Depth * 2)
	dst = append(dst, 1, l.Profile, l.Level, byte(l.Chroma)<<6|depth<<3|depth, 0xFF)
	dst = binary.BigEndian.AppendUint32(dst, uint32(l.Width))
	dst = binary.BigEndian.AppendUint32(dst, uint32(l.Height))
	dst = append(dst, 0xFF)
	position := len(dst)
	dst = append(dst, 0)
	for i := range l.arrays {
		if a := &l.arrays[i]; len(a.units) > 0 {
			dst = a.appendTo(dst, true)
			dst[position]++
		}
	}
	return dst
}
