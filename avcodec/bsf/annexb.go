// Filters that change MP4 packets to the form with start codes
// Copyright (c) 2007 Benoit Fouet <benoit.fouet@free.fr>
// Copyright (c) 2013 Anton Khirnov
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

// Ported to Go from libavcodec/bsf/h264_mp4toannexb.c, hevc_mp4toannexb.c and vvc_mp4toannexb.c in FFmpeg 9.1.

package bsf

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, d := range []struct {
		name   string
		codec  avcodec.ID
		create func() recordReader
		// smallest is the size of the smallest correct unit. The filter ignores empty units if it is zero.
		smallest int
	}{
		{"h264_mp4toannexb", avcodec.H264, func() recordReader { return &sizedH264{} }, 0},
		{"hevc_mp4toannexb", avcodec.HEVC, func() recordReader { return &sizedHEVC{} }, 2},
		{"vvc_mp4toannexb", avcodec.VVC, func() recordReader { return &sizedVVC{} }, 2},
	} {
		avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
			Name: d.name, Codecs: []avcodec.ID{d.codec},
			New: func(format *avcodec.BitstreamFormat, _ *avutil.Options) (avcodec.BitstreamFilter, error) {
				return newStartCodeFilter(format, d.create(), d.smallest)
			},
		})
	}
}

// errUnitSize is the error for a packet with a unit that is not complete.
var errUnitSize = fmt.Errorf("the size of a NAL unit is not correct: %w", avutil.ErrInvalidData)

// recordReader is the part of a startCodeFilter that is different for each codec.
type recordReader interface {
	// isRecord tells if new extradata in a packet is a configuration record.
	isRecord(extradata []byte) bool

	// readRecord reads a configuration record. The results are the number of bytes in the size of each unit and the
	// parameter sets with start codes.
	readRecord(record []byte) (sizeBytes int, extradata []byte, err error)

	// appendPacket writes the units of a packet and the necessary parameter sets at the end of a buffer.
	//
	// Parameters:
	//   - dst: the buffer.
	//   - units: the units. None of them is empty.
	appendPacket(dst []byte, units [][]byte) ([]byte, error)

	// Flush prepares for packets from a different time.
	Flush()
}

// startCodeFilter replaces the sizes of the NAL units with start codes. It also adds the parameter sets to the key frames.
type startCodeFilter struct {
	recordReader
	smallest  int // The size of the smallest correct unit.
	sizeBytes int // The number of bytes in the size of a unit. It is zero if the packets already have start codes.
	units     [][]byte
}

// newStartCodeFilter makes a filter.
//
// Parameters:
//   - format: the format of the input. The function changes it.
//   - reader: the part for the codec.
//   - smallest: the size of the smallest correct unit.
func newStartCodeFilter(format *avcodec.BitstreamFormat, reader recordReader, smallest int) (avcodec.BitstreamFilter, error) {
	f := &startCodeFilter{recordReader: reader, smallest: smallest}
	if len(format.Extradata) > 0 && !nal.HasStartCode(format.Extradata) {
		var err error
		if f.sizeBytes, format.Extradata, err = reader.readRecord(format.Extradata); err != nil {
			return nil, err
		}
		reader.Flush()
	}
	return f, nil
}

// Filter implements [avcodec.BitstreamFilter].
func (f *startCodeFilter) Filter(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	if p == nil {
		return nil
	}
	if record := p.SideData.Get(avcodec.SideNewExtradata); f.isRecord(record) {
		sizeBytes, _, err := f.readRecord(record)
		if err != nil {
			return err
		}
		f.sizeBytes = sizeBytes
		f.Flush()
		p.SideData.Delete(avcodec.SideNewExtradata)
	}
	if f.sizeBytes == 0 {
		return emit(p)
	}
	if err := f.split(p.Data); err != nil {
		return err
	}
	const spareSize = 1024 // This is sufficient for the start codes and the parameter sets of most packets.
	buffer := avutil.NewBuffer(len(p.Data) + spareSize)
	defer buffer.Release()
	data, err := f.appendPacket(buffer.Data[:0], f.units)
	if err != nil {
		return err
	}
	if cap(data) != cap(buffer.Data) {
		p.SetBuffer(nil, data) // The function append moved the data to new memory.
	} else {
		p.SetBuffer(buffer, data)
	}
	return emit(p)
}

// split finds the units of a packet.
//
// Parameters:
//   - data: the packet.
func (f *startCodeFilter) split(data []byte) error {
	f.units = f.units[:0]
	for len(data) > 0 {
		size, isShort := 0, len(data) < f.sizeBytes
		for i := range f.sizeBytes {
			size <<= 8
			if i < len(data) {
				size |= int(data[i])
			}
		}
		if data = data[min(f.sizeBytes, len(data)):]; size > len(data) || size < f.smallest || isShort && size > 0 {
			return errUnitSize
		}
		if size > 0 {
			f.units = append(f.units, data[:size])
		}
		data = data[size:]
	}
	return nil
}

// sizedH264 contains the parameter sets of an H.264 stream.
type sizedH264 struct {
	sps, pps       []byte // They have start codes.
	newPicture     bool   // The next key slice starts a picture.
	hasSPS, hasPPS bool   // The present picture already has the parameter sets.
}

// isRecord implements recordReader.
func (h *sizedH264) isRecord(extradata []byte) bool { return len(extradata) > 0 && extradata[0] == 1 }

// readRecord implements recordReader.
func (h *sizedH264) readRecord(record []byte) (sizeBytes int, extradata []byte, err error) {
	if len(record) < 7 {
		return 0, nil, fmt.Errorf("the H.264 configuration record is too short: %w", avutil.ErrInvalidData)
	}
	sizeBytes = int(record[4]&3) + 1
	rest := record[6:]
	if extradata, rest, err = appendArray(nil, rest, int(record[5]&0x1F)); err != nil || len(rest) == 0 {
		return 0, nil, errUnitSize
	}
	end := len(extradata)
	if extradata, _, err = appendArray(extradata, rest[1:], int(rest[0])); err != nil {
		return 0, nil, errUnitSize
	}
	if end > 0 {
		h.sps = bytes.Clone(extradata[:end])
	}
	if end < len(extradata) {
		h.pps = bytes.Clone(extradata[end:])
	}
	return sizeBytes, extradata, nil
}

// appendArray writes the units of a configuration record with start codes at the end of a buffer. The result rest is the
// data after the units.
//
// Parameters:
//   - dst: the buffer.
//   - data: the units. Each one has a size of 2 bytes.
//   - count: the number of units.
func appendArray(dst, data []byte, count int) (result, rest []byte, err error) {
	for range count {
		if len(data) < 2 {
			return dst, nil, errUnitSize
		}
		size := int(binary.BigEndian.Uint16(data))
		if data = data[2:]; size > len(data) {
			return dst, nil, errUnitSize
		}
		dst, data = nal.AppendLong(dst, data[:size]), data[size:]
	}
	return dst, data, nil
}

// Flush implements recordReader.
func (h *sizedH264) Flush() { h.newPicture, h.hasSPS, h.hasPPS = true, false, false }

// appendPacket implements recordReader.
func (h *sizedH264) appendPacket(dst []byte, units [][]byte) ([]byte, error) {
	h.updateSets(units)
	for _, unit := range units {
		kind := unit[0] & 0x1F
		second := byte(0)
		if len(unit) > 1 {
			second = unit[1]
		}
		const bufferingPeriod = 0
		switch kind {
		case nal.H264SPS:
			h.hasSPS, h.newPicture = true, true
		case nal.H264PPS:
			h.hasPPS, h.newPicture = true, true
			if !h.hasSPS && len(h.sps) > 0 {
				dst = append(dst, h.sps...)
				h.hasSPS = true
			}
		case nal.H264Messages:
			if second == bufferingPeriod && !h.hasSPS && !h.hasPPS {
				dst = append(append(dst, h.sps...), h.pps...)
				h.hasSPS, h.hasPPS = len(h.sps) > 0, len(h.pps) > 0
			}
		case nal.H264KeySlice:
			// The first bit is one in the first slice of a picture.
			if h.newPicture = h.newPicture || second&0x80 != 0; !h.newPicture || h.hasPPS {
				break
			}
			if !h.hasSPS {
				dst = append(dst, h.sps...)
				h.newPicture = false
			}
			dst = append(dst, h.pps...)
		}
		dst = nal.H264.AppendUnit(dst, unit, len(dst) == 0)
		if kind == nal.H264Slice {
			h.Flush()
		}
	}
	return dst, nil
}

// updateSets replaces the parameter sets of the record with those in a packet.
//
// Parameters:
//   - units: the units of the packet.
func (h *sizedH264) updateSets(units [][]byte) {
	hasSPS, hasPPS := false, false
	for _, unit := range units {
		set, found := &h.sps, &hasSPS
		switch unit[0] & 0x1F {
		case nal.H264SPS:
		case nal.H264PPS:
			set, found = &h.pps, &hasPPS
		default:
			continue
		}
		if !*found {
			*set, *found = (*set)[:0], true
		}
		*set = nal.AppendLong(*set, unit)
	}
}

// recordUnit is a unit from the configuration record of HEVC.
type recordUnit struct {
	kind    byte
	data    []byte
	waiting bool // The present packet does not have the unit yet.
}

// sizedHEVC contains the parameter sets and the messages of an HEVC stream.
type sizedHEVC struct {
	units   []recordUnit
	written uint32 // A bit for each type of unit that the present packet already has.
	hasSPS  bool   // The present packet has a sequence parameter set.
}

// isRecord implements recordReader.
func (h *sizedHEVC) isRecord(extradata []byte) bool {
	const recordSize = 23
	return len(extradata) >= recordSize && (extradata[0] == 1 || extradata[0] == 0 && (extradata[1] != 0 || extradata[2] > 1))
}

// readRecord implements recordReader.
func (h *sizedHEVC) readRecord(record []byte) (sizeBytes int, extradata []byte, err error) {
	const (
		headerSize = 23
		mostUnits  = 2048
	)
	if len(record) < headerSize {
		return 0, record, nil // FFmpeg uses the packets as they are.
	}
	var units []recordUnit
	rest := record[headerSize:]
	for range record[headerSize-1] {
		if len(rest) < 3 {
			return 0, nil, errUnitSize
		}
		kind, count := rest[0]&0x3F, int(binary.BigEndian.Uint16(rest[1:]))
		if !nal.HEVC.IsParameterSet(kind) && kind != nal.HEVCPrefixMessages && kind != nal.HEVCSuffixMessages {
			return 0, nil, fmt.Errorf("type %d of a unit in the HEVC record is not correct: %w", kind, avutil.ErrInvalidData)
		}
		if rest = rest[3:]; len(units)+count > mostUnits {
			return 0, nil, fmt.Errorf("the HEVC record has too many units: %w", avutil.ErrInvalidData)
		}
		for range count {
			start := len(extradata)
			if extradata, rest, err = appendArray(extradata, rest, 1); err != nil || len(extradata)-start < 6 {
				return 0, nil, errUnitSize
			}
			units = append(units, recordUnit{kind: kind, data: bytes.Clone(extradata[start:])})
		}
	}
	h.units = units
	return int(record[21]&3) + 1, extradata, nil
}

// Flush implements recordReader.
func (h *sizedHEVC) Flush() {}

// appendPacket implements recordReader.
func (h *sizedHEVC) appendPacket(dst []byte, units [][]byte) ([]byte, error) {
	isKey := false
	for _, unit := range units {
		kind := unit[0] >> 1 & 0x3F
		isKey = isKey || kind >= nal.HEVCKeyFirst && kind <= nal.HEVCKeyLast
	}
	h.written, h.hasSPS = 0, false
	for i := range h.units {
		h.units[i].waiting = isKey
	}
	if isKey {
		h.removeRepeated(units)
	}
	for _, unit := range units {
		kind := unit[0] >> 1 & 0x3F
		if isKey {
			dst = h.appendBefore(dst, kind)
		}
		h.hasSPS = h.hasSPS || kind == nal.HEVCSPS
		dst = nal.AppendLong(dst, unit)
	}
	if isKey {
		dst = h.appendKind(dst, nal.HEVCSuffixMessages)
	}
	return dst, nil
}

// removeRepeated finds the parameter sets of the record that the packet also has before its picture. The filter does not
// write them again.
//
// Parameters:
//   - units: the units of the packet.
func (h *sizedHEVC) removeRepeated(units [][]byte) {
	const mostChecks = 128
	checks, highest := 0, byte(nal.HEVCVPS)
	for _, unit := range units {
		kind := unit[0] >> 1 & 0x3F
		if kind >= nal.HEVCKeyFirst && kind <= nal.HEVCKeyLast {
			return
		}
		if kind == nal.HEVCPrefixMessages {
			highest = nal.HEVCPPS // The messages need all the parameter sets before them.
		}
		if !nal.HEVC.IsParameterSet(kind) || kind < highest {
			continue
		}
		if highest = kind; checks >= mostChecks {
			continue
		}
		checks++
		for i := range h.units {
			if u := &h.units[i]; u.kind == kind && bytes.Equal(u.data[4:], unit) {
				u.waiting = false
			}
		}
	}
}

// appendBefore writes the units of the record that must be before a unit of the packet.
//
// Parameters:
//   - dst: the buffer.
//   - kind: the type of the unit of the packet.
func (h *sizedHEVC) appendBefore(dst []byte, kind byte) []byte {
	order := [...]byte{nal.HEVCVPS, nal.HEVCSPS, nal.HEVCPPS, nal.HEVCPrefixMessages, nal.HEVCSuffixMessages}
	count := 0
	switch {
	case nal.HEVC.IsParameterSet(kind):
		count = int(kind) - nal.HEVCVPS + 1
	case kind == nal.HEVCPrefixMessages:
		count = 2
	case kind == nal.HEVCSuffixMessages:
		count = 5
	case kind <= nal.HEVCSliceLast:
		count = 4
	}
	for _, other := range order[:count] {
		dst = h.appendKind(dst, other)
	}
	if kind == nal.HEVCPrefixMessages && h.hasSPS {
		dst = h.appendKind(dst, nal.HEVCPPS)
	}
	return dst
}

// appendKind writes all units of one type from the record, if the packet does not have them yet.
//
// Parameters:
//   - dst: the buffer.
//   - kind: the type.
func (h *sizedHEVC) appendKind(dst []byte, kind byte) []byte {
	bit := uint32(1) << (kind - nal.HEVCVPS)
	if h.written&bit != 0 {
		return dst
	}
	h.written |= bit
	for i := range h.units {
		if u := &h.units[i]; u.waiting && u.kind == kind {
			dst = append(dst, u.data...)
			u.waiting = false
			h.hasSPS = h.hasSPS || kind == nal.HEVCSPS
		}
	}
	return dst
}

// sizedVVC contains the parameter sets of a VVC stream.
type sizedVVC struct{ extradata []byte }

// isRecord implements recordReader. The filter does not use new extradata.
func (v *sizedVVC) isRecord([]byte) bool { return false }

// readRecord implements recordReader.
func (v *sizedVVC) readRecord(record []byte) (sizeBytes int, extradata []byte, err error) {
	const smallest = 23
	if len(record) < smallest {
		return 0, record, nil
	}
	sizeBytes = int(record[0]>>1&3) + 1
	position := 1
	if record[0]&1 != 0 { // The profile and the level.
		layers := int(record[2] >> 4 & 7)
		constraintBytes := int(record[4] & 0x3F)
		position = 8 + max(constraintBytes-1, 0)
		if layers > 1 {
			position++
		}
		if position >= len(record) {
			return 0, nil, errUnitSize
		}
		position += 1 + 4*int(record[position]) + 6
	}
	if position >= len(record) {
		return 0, nil, errUnitSize
	}
	arrays, rest := record[position], record[position+1:]
	for range arrays {
		if len(rest) < 3 {
			return 0, nil, errUnitSize
		}
		kind, count := rest[0]&0x1F, 1
		rest = rest[1:]
		switch kind {
		case nal.VVCOperatingPoint, nal.VVCDecoding: // These arrays have only one unit.
		case nal.VVCVPS, nal.VVCSPS, nal.VVCPPS, nal.VVCPrefixMessages, nal.VVCSuffixMessages:
			count, rest = int(binary.BigEndian.Uint16(rest)), rest[2:]
		default:
			return 0, nil, fmt.Errorf("type %d of a unit in the VVC record is not correct: %w", kind, avutil.ErrInvalidData)
		}
		if extradata, rest, err = appendArray(extradata, rest, count); err != nil {
			return 0, nil, err
		}
	}
	v.extradata = extradata
	return sizeBytes, extradata, nil
}

// Flush implements recordReader.
func (v *sizedVVC) Flush() {}

// appendPacket implements recordReader.
func (v *sizedVVC) appendPacket(dst []byte, units [][]byte) ([]byte, error) {
	isKey := false
	for _, unit := range units {
		kind := unit[1] >> 3
		isKey = isKey || kind >= nal.VVCKeyFirst && kind <= nal.VVCKeyLast
	}
	for _, unit := range units {
		// The parameter sets come before the header of the picture.
		if isKey && unit[1]>>3 != nal.VVCDelimiter {
			dst, isKey = append(dst, v.extradata...), false
		}
		dst = nal.AppendLong(dst, unit)
	}
	return dst, nil
}
