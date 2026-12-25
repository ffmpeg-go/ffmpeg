// Parameter sets in the configuration records of HEVC and VVC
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

// Ported to Go from libavformat/hevc.c and libavformat/vvc.c in FFmpeg 9.1.

package isom

import (
	"encoding/binary"
	"fmt"
	"iter"
	"math"

	"github.com/ffmpeg-go/ffmpeg/avcodec/nal"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
)

// unitHeader is the size of the header of a unit in HEVC and VVC.
const unitHeader = 2

// unitArray contains the units of one type in a configuration record.
type unitArray struct {
	kind     byte // The type of the units.
	complete bool // The stream has no other units of this type.
	units    [][]byte
}

// add adds a unit.
//
// Parameters:
//   - unit: the unit without its start code.
func (a *unitArray) add(unit []byte) error {
	if len(a.units) >= math.MaxUint16 || len(unit) > math.MaxUint16 {
		return fmt.Errorf("the extradata has too many or too large units: %w", avutil.ErrInvalidData)
	}
	a.units = append(a.units, unit)
	return nil
}

// appendTo writes the array to a configuration record.
//
// Parameters:
//   - dst: the function appends the array to this slice.
//   - counted: true to write the number of units.
func (a *unitArray) appendTo(dst []byte, counted bool) []byte {
	kind := a.kind
	if a.complete {
		kind |= 0x80
	}
	dst = append(dst, kind)
	if counted {
		dst = binary.BigEndian.AppendUint16(dst, uint16(len(a.units)))
	}
	for _, unit := range a.units {
		dst = append(binary.BigEndian.AppendUint16(dst, uint16(len(unit))), unit...)
	}
	return dst
}

// unitsWithHeader returns the units with a complete header in data with start codes.
//
// Parameters:
//   - data: the data.
func unitsWithHeader(data []byte) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		for unit := range nal.Units(data) {
			if len(unit) >= unitHeader && !yield(unit) {
				return
			}
		}
	}
}

// configurationError makes the error for a configuration that is not correct.
//
// Parameters:
//   - codec: the name of the codec.
func configurationError(codec string) error {
	return fmt.Errorf("the %s configuration is not correct: %w", codec, avutil.ErrInvalidData)
}

// skipCodes skips Exp-Golomb codes. Signed codes and unsigned codes have the same size.
//
// Parameters:
//   - r: the data.
//   - count: the number of codes.
func skipCodes(r *bitio.Reader, count int) {
	for range count {
		r.UE()
	}
}
