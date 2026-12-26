// Objects of Media over QUIC
// Copyright (c) 2026 The ffmpeg-go authors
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

package moq

import (
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

// object is one frame of a track, or information about the end of a group or of the track.
type object struct {
	group, number uint64 // The position in the track.
	properties    properties
	status        objectStatus
	packet        *avcodec.Packet // The contents. It is nil if the status is not normal.
}

// objectStatus tells the function of an object.
type objectStatus uint64

// These are the values of [objectStatus].
const (
	normalObject objectStatus = 0
	endOfGroup   objectStatus = 3 // The group has no object with this number or a larger number.
	endOfTrack   objectStatus = 4 // The track has no object at this position or after it.
)

// fetchHeader is the type of a stream with older objects.
const fetchHeader = 0x05

// These are the bits in the type of a stream with new objects.
const (
	subgroupHasProperties   = 0x01
	subgroupNumberMode      = 0x06 // Tells where the number of the subgroup is.
	subgroupFirstObject     = 0x02 // The number of the first object is the number of the subgroup.
	subgroupHasNumber       = 0x04
	subgroupEndsGroup       = 0x08 // The last object of the stream is the last object of the group.
	subgroupMarker          = 0x10
	subgroupDefaultPriority = 0x20
	subgroupStarts          = 0x40 // The first object of the stream is the first object of the subgroup.
	subgroupBits            = 0x7F
)

// isSubgroup tells if a stream contains new objects.
//
// Parameters:
//   - kind: the type of the stream.
func isSubgroup(kind uint64) bool {
	return kind <= subgroupBits && kind&subgroupMarker != 0 && kind&subgroupNumberMode != subgroupNumberMode
}

// These are the bits in the type of a packet with one object.
const (
	datagramHasProperties   = 0x01
	datagramEndsGroup       = 0x02
	datagramIsFirst         = 0x04 // The number of the object is zero.
	datagramDefaultPriority = 0x08
	datagramHasStatus       = 0x20
	datagramBits            = 0x2F
)

// subgroupHeader is the start of a stream with new objects.
type subgroupHeader struct {
	kind  uint64
	alias uint64 // The number of the track.
	group uint64
}

// readSubgroupHeader reads the start of a stream. Refer to section 11.3.1 of the transport specification.
//
// Parameters:
//   - r: the stream. It is after the type.
//   - kind: the type.
func readSubgroupHeader(r byteReader, kind uint64) (h subgroupHeader, err error) {
	h.kind = kind
	if h.alias, err = readNumber(r); err == nil {
		h.group, err = readNumber(r)
	}
	if err == nil && kind&subgroupNumberMode == subgroupHasNumber {
		_, err = readNumber(r)
	}
	if err == nil && kind&subgroupDefaultPriority == 0 {
		_, err = r.ReadByte()
	}
	return h, incomplete(err)
}

// appendTo writes the header at the end of a buffer. The number of the subgroup is the number of the first object.
//
// Parameters:
//   - dst: the buffer.
func (h *subgroupHeader) appendTo(dst []byte) []byte {
	return appendNumber(appendNumber(appendNumber(dst, h.kind), h.alias), h.group)
}

// objectReader reads the objects of a stream.
type objectReader interface {
	// next reads the next object. The error is [io.EOF] at the end of the stream.
	next() (*object, error)
}

// subgroupReader reads new objects.
type subgroupReader struct {
	byteReader
	subgroupHeader
	previous uint64
	started  bool
}

// next implements [objectReader].
func (s *subgroupReader) next() (*object, error) {
	delta, err := readNumber(s)
	if err != nil {
		return nil, err
	}
	o := &object{group: s.group, number: delta}
	if s.started {
		if delta >= math.MaxUint64-s.previous {
			return nil, &sessionError{deltaOverflow, "the number of an object is too large"}
		}
		o.number = s.previous + delta + 1
	}
	s.previous, s.started = o.number, true
	if s.kind&subgroupHasProperties != 0 {
		if o.properties, err = readProperties(s); err != nil {
			return nil, err
		}
	}
	size, err := readNumber(s)
	if err != nil {
		return nil, incomplete(err)
	}
	if size == 0 {
		status, err := readNumber(s)
		if err != nil {
			return nil, incomplete(err)
		}
		if o.status = objectStatus(status); o.status != normalObject {
			return o, o.check()
		}
	}
	return o, o.read(s, size)
}

// check returns an error if the status is not correct.
func (o *object) check() error {
	if o.status != normalObject && (o.status != endOfGroup && o.status != endOfTrack || len(o.properties) > 0) {
		return &sessionError{badObjectStatus, "the status of an object is not correct"}
	}
	return nil
}

// readProperties reads the properties of an object, with their size before them.
//
// Parameters:
//   - r: the stream.
func readProperties(r byteReader) (properties, error) {
	size, err := readNumber(r)
	if err != nil {
		return nil, incomplete(err)
	}
	if size > largestMessage {
		return nil, &sessionError{fieldTooLong, "the properties of an object are too long"}
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, incomplete(err)
	}
	f := fields{data: data}
	list := f.properties()
	return list, f.err
}

// read reads the contents of an object.
//
// Parameters:
//   - r: the stream.
//   - size: the number of bytes.
func (o *object) read(r io.Reader, size uint64) error {
	const usualObject, largestObject = 1 << 20, 1 << 27
	if size > largestObject {
		return &sessionError{malformedObject, "an object is too large"}
	}
	o.packet = new(avcodec.Packet)
	if size > usualObject {
		// The size can be incorrect. Thus the memory grows with the data that arrives.
		data, err := io.ReadAll(io.LimitReader(r, int64(size)))
		if o.packet.Data = data; err == nil && uint64(len(data)) < size {
			err = io.ErrUnexpectedEOF
		}
		return err
	}
	o.packet.Allocate(int(size))
	if _, err := io.ReadFull(r, o.packet.Data); err != nil {
		o.release()
		return incomplete(err)
	}
	return nil
}

// release gives the memory back.
func (o *object) release() {
	if o.packet != nil {
		o.packet.Release()
		o.packet = nil
	}
}

// These are the bits before an object in a stream with older objects.
const (
	fetchNumberMode    = 0x03
	fetchHasNumber     = 0x03
	fetchHasObject     = 0x04
	fetchHasGroup      = 0x08
	fetchHasPriority   = 0x10
	fetchHasProperties = 0x20
	fetchIsDatagram    = 0x40
	fetchBits          = 0x7F
)

// These numbers replace the bits. They tell that some objects do not exist.
const (
	fetchEndOfGroup  = 0x80
	fetchEndOfTrack  = 0x81
	fetchNoRange     = 0x08C // The objects do not exist. For the next three numbers, the server does not have the objects.
	fetchUnknown     = 0x10C
	fetchTimedOut    = 0x20C
	fetchRemoved     = 0x40C
	lastObjectNumber = math.MaxUint64
)

// fetchReader reads older objects. Refer to section 11.4 of the transport specification.
type fetchReader struct {
	byteReader
	group, number uint64 // The position of the previous object.
	started       bool
}

// next implements [objectReader].
func (f *fetchReader) next() (*object, error) {
	for {
		flags, err := readNumber(f)
		if err != nil {
			return nil, err
		}
		switch flags {
		case fetchEndOfGroup, fetchEndOfTrack:
			if !f.started {
				return nil, &sessionError{malformedObject, "a stream has no first object"}
			}
			status := endOfGroup
			if flags == fetchEndOfTrack {
				status = endOfTrack
			}
			o := &object{group: f.group, number: f.number + 1, status: status}
			f.number = lastObjectNumber
			return o, nil
		case fetchNoRange, fetchUnknown, fetchTimedOut, fetchRemoved:
			// The position is the last object of the range. For a range, the difference of the groups has no offset.
			if err := f.move(fetchHasGroup|fetchHasObject, 0); err != nil {
				return nil, err
			}
			continue
		}
		if flags > fetchBits || !f.started && flags&(fetchHasGroup|fetchHasObject) != fetchHasGroup|fetchHasObject {
			return nil, &sessionError{malformedObject, "the start of an object is not correct"}
		}
		return f.read(flags)
	}
}

// move reads the position of an object.
//
// Parameters:
//   - flags: the bits before the object.
//   - offset: 1 for an object, and 0 for a range.
func (f *fetchReader) move(flags, offset uint64) error {
	var group, number uint64
	var err error
	hasGroup, hasNumber := flags&fetchHasGroup != 0, flags&fetchHasObject != 0
	if hasGroup {
		if group, err = readNumber(f); err != nil {
			return incomplete(err)
		}
	}
	if flags&fetchNumberMode == fetchHasNumber && flags&fetchIsDatagram == 0 {
		if _, err = readNumber(f); err != nil {
			return incomplete(err)
		}
	}
	if hasNumber {
		if number, err = readNumber(f); err != nil {
			return incomplete(err)
		}
	}
	isNewGroup := hasGroup && (offset == 1 || group > 0)
	first := !f.started
	f.started = true
	switch {
	case first:
		f.group, f.number = group, number
		return nil
	case isNewGroup && hasNumber:
		f.number = number
	case hasNumber:
		f.number += number + 1 + offset
	default:
		f.number++
	}
	if isNewGroup {
		if group > math.MaxUint64-f.group-offset {
			return &sessionError{deltaOverflow, "the number of a group is too large"}
		}
		f.group += group + offset
	}
	return nil
}

// read reads an object after its bits.
//
// Parameters:
//   - flags: the bits.
func (f *fetchReader) read(flags uint64) (*object, error) {
	if err := f.move(flags, 1); err != nil {
		return nil, err
	}
	o := &object{group: f.group, number: f.number}
	if flags&fetchHasPriority != 0 {
		if _, err := f.ReadByte(); err != nil {
			return nil, incomplete(err)
		}
	}
	if flags&fetchHasProperties != 0 {
		var err error
		if o.properties, err = readProperties(f); err != nil {
			return nil, err
		}
	}
	size, err := readNumber(f)
	if err != nil {
		return nil, incomplete(err)
	}
	return o, o.read(f, size)
}

// parseDatagram reads an object from a packet that is not part of a stream. Refer to section 11.2.1 of the transport specification.
//
// Parameters:
//   - data: the packet.
//
// The results are the number of the track, the object, and true if the object is the last one of its group. The object is nil if the packet
// contains no media.
func parseDatagram(data []byte) (alias uint64, o *object, isLast bool, err error) {
	const padding = 0x132B3E29
	f := fields{data: data}
	kind := f.number()
	if f.err != nil || kind == padding {
		return 0, nil, false, f.err
	}
	if kind&^datagramBits != 0 || kind&datagramHasStatus != 0 && kind&datagramEndsGroup != 0 {
		return 0, nil, false, &sessionError{badStreamHeader, "the type of a packet is not correct"}
	}
	o = new(object)
	alias, o.group = f.number(), f.number()
	if kind&datagramIsFirst == 0 {
		o.number = f.number()
	}
	if kind&datagramDefaultPriority == 0 {
		f.take(1)
	}
	if kind&datagramHasProperties != 0 {
		inner := fields{data: f.bytes(largestMessage)}
		if o.properties = inner.properties(); inner.err != nil {
			f.err = inner.err
		}
	}
	if kind&datagramHasStatus != 0 {
		o.status = objectStatus(f.number())
	}
	if f.err != nil {
		return 0, nil, false, f.err
	}
	if err := o.check(); err != nil {
		return 0, nil, false, err
	}
	if o.status == normalObject {
		o.packet = new(avcodec.Packet)
		o.packet.Allocate(len(f.data))
		copy(o.packet.Data, f.data)
	}
	return alias, o, kind&datagramEndsGroup != 0, nil
}
