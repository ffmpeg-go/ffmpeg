// The units of the H.264 stream
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from encoder/encoder.c, common/bitstream.c and encoder/set.c in x264 core 165, commit b35605ac.

package x264

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// UnitType is the type of a unit in the stream (NAL unit).
type UnitType int

// These are the values of [UnitType] that the encoder writes.
const (
	UnitSlice       UnitType = 1
	UnitSliceIDR    UnitType = 5
	UnitMessage     UnitType = 6 // Supplemental data (SEI).
	UnitSequenceSet UnitType = 7
	UnitPictureSet  UnitType = 8
	UnitDelimiter   UnitType = 9
	UnitFiller      UnitType = 12
)

// These are the priorities of units. A decoder can ignore units with the priority zero.
const (
	priorityDisposable = iota
	priorityLow
	priorityHigh
	priorityHighest
)

// Unit is a unit of the stream with its start code or its size.
type Unit struct {
	Type            UnitType
	Priority        int
	Data            []byte
	FirstMacroblock int // The first and the last macroblock of a slice.
	LastMacroblock  int
	Padding         int // The number of bytes at the end that are only filler data.
}

// unitOverhead is the number of bytes for the start code and the header of a unit.
const unitOverhead = 5

// unitWriter writes the units of a picture.
type unitWriter struct {
	bitWriter
	list    []Unit // The data of the units in this list has no headers.
	start   int    // The position of the current unit in bytes.
	current Unit
}

// reset removes all units. The memory of the units is available again.
func (w *unitWriter) reset() {
	w.Writer = bitio.NewWriter(w.Bytes())
	w.list = w.list[:0]
}

// begin starts a unit.
//
// Parameters:
//   - kind: the type.
//   - priority: the priority.
func (w *unitWriter) begin(kind UnitType, priority int) {
	w.start = len(w.Bytes())
	w.current = Unit{Type: kind, Priority: priority}
}

// end completes the unit. It returns the number of bytes in the unit without the overhead.
func (w *unitWriter) end() int {
	w.current.Data = w.Bytes()[w.start:]
	w.list = append(w.list, w.current)
	return len(w.current.Data)
}

// complete returns the units with their headers.
//
// Parameters:
//   - p: the settings.
//   - units: the units without headers.
//   - first: the first unit is the first unit of the picture.
func (p *Parameters) complete(units []Unit, first bool) []Unit {
	size := 0
	for i := range units {
		size += len(units[i].Data) + units[i].Padding + unitOverhead
	}
	buffer := make([]byte, 0, size+size/64)
	starts := make([]int, len(units)+1)
	for i := range units {
		buffer = p.appendUnit(buffer, &units[i], first && i == 0)
		starts[i+1] = len(buffer)
	}
	result := make([]Unit, len(units))
	for i, u := range units {
		u.Data = buffer[starts[i]:starts[i+1]:starts[i+1]]
		result[i] = u
	}
	return result
}

// appendUnit adds the header to a unit.
//
// Parameters:
//   - dst: the unit goes to the end of these bytes.
//   - u: the unit. The function changes the size of the padding to the number of bytes that it writes.
//   - first: this is the first unit of the picture.
func (p *Parameters) appendUnit(dst []byte, u *Unit, first bool) []byte {
	start := len(dst)
	switch {
	case !p.AnnexB:
		dst = append(dst, 0, 0, 0, 0) // The size replaces these bytes.
	case first || u.Type == UnitSequenceSet || u.Type == UnitPictureSet || p.AVCIntraClass != 0:
		dst = append(dst, 0, 0, 0, 1)
	default:
		dst = append(dst, 0, 0, 1)
	}
	dst = append(dst, byte(u.Priority<<5)|byte(u.Type))
	dst = nal.AppendPayload(dst, u.Data)
	if p.AVCIntraClass != 0 {
		u.Padding = max(len(u.Data)+u.Padding+unitOverhead-(len(dst)-start), 0)
		dst = append(dst, make([]byte, u.Padding)...)
	}
	if !p.AnnexB {
		binary.BigEndian.PutUint32(dst[start:], uint32(len(dst)-start-4))
	}
	return dst
}

// overhead returns the number of bytes for the header of the last unit if it has a message.
func (h *coder[P]) messageOverhead() int {
	short := h.param.AnnexB && h.param.AVCIntraClass == 0 && len(h.units.list) > 1
	return unitOverhead - toInt(short)
}

// writeSets writes the two parameter sets. It returns the number of bytes.
func (h *coder[P]) writeSets() (size int) {
	w, p := &h.units, h.param
	w.begin(UnitSequenceSet, priorityHighest)
	h.sps.write(&w.bitWriter, p.Depth)
	size = w.end()
	if p.AVCIntraClass != 0 {
		// The delimiter and this set have a total of 256 bytes.
		padding := 256 - w.Len()/8 - 2*unitOverhead
		w.list[len(w.list)-1].Padding = padding
		size += padding
	}
	w.begin(UnitPictureSet, priorityHighest)
	h.pps.write(&w.bitWriter, h.sps, p.Depth)
	length := w.end()
	if p.AVCIntraClass != 0 {
		total := 256
		if p.AVCIntraFlavor == FlavorSony {
			// This variant has a large set and no messages with padding.
			total += pick(p.Height >= 1080, 18, 10) * 512
		}
		w.list[len(w.list)-1].Padding = total - length - unitOverhead
		length = total - unitOverhead
	}
	return size + length + 2*unitOverhead
}
