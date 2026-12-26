// RTP input of the codecs of QuickTime
// Copyright (c) 2010 Martin Storsjo
// Copyright (c) 2010 Ronald S. Bultje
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

// Ported to Go from libavformat/rtpdec_qcelp.c, rtpdec_qdm2.c and rtpdec_svq3.c in FFmpeg 9.1.

package rtp

import (
	"encoding/binary"
	"errors"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

// qcelpSizes lists the sizes of the frames for each value of their first byte.
var qcelpSizes = [...]int{1, 4, 8, 17, 35}

// qcelpUnpacker receives QCELP. A sender can put the frames into a different order, so that a missing packet does not make a long
// gap. Refer to RFC 2658.
type qcelpUnpacker struct {
	*Receiver
	group [][]byte // The other frames in each packet of the present group. A packet that did not arrive has no frames.
	count int      // The number of packets in a group.
}

// newQCELPUnpacker makes a [qcelpUnpacker].
//
// Parameters:
//   - r: the receiver.
func newQCELPUnpacker(r *Receiver) (unpacker, error) { return &qcelpUnpacker{Receiver: r}, nil }

// frame removes the first frame from the data.
//
// Parameters:
//   - data: the data. The function changes it.
func (*qcelpUnpacker) frame(data *[]byte) []byte {
	if len(*data) == 0 || int((*data)[0]) >= len(qcelpSizes) {
		return nil
	}
	size := qcelpSizes[(*data)[0]]
	if size > len(*data) {
		return nil
	}
	first := (*data)[:size]
	*data = (*data)[size:]
	return first
}

// unpack implements [unpacker]. The first frames of the packets in a group are consecutive, and then the second frames.
func (q *qcelpUnpacker) unpack(a *arrival) error {
	const mostCount = 6
	if len(a.data) < 2 {
		return errShort
	}
	count, index := int(a.data[0]>>3&7)+1, int(a.data[0]&7)
	if count > mostCount || index >= count {
		return errors.New("QCELP: the position of the packet in its group is not correct")
	}
	if count != q.count {
		q.group, q.count = q.group[:0], count
	}
	if index < len(q.group) {
		q.endGroup() // The last packet of the group before did not arrive.
	}
	for len(q.group) < index {
		q.group = append(q.group, nil)
	}
	data := a.data[1:]
	first := q.frame(&data)
	if first == nil {
		return errSize
	}
	q.emitAt(a.time, true, first)
	if q.group = append(q.group, append([]byte(nil), data...)); len(q.group) == count {
		q.endGroup()
	}
	return nil
}

// endGroup sends the frames of the group after the first frame of each packet.
func (q *qcelpUnpacker) endGroup() {
	for len(q.group) < q.count {
		q.group = append(q.group, nil)
	}
	for {
		var frames [][]byte
		found := false
		for i := range q.group {
			next := q.frame(&q.group[i])
			if found = found || next != nil; next == nil {
				next = []byte{0} // This is a frame without sound.
			}
			frames = append(frames, next)
		}
		if !found {
			break
		}
		for _, f := range frames {
			q.emitAt(0, false, f)
		}
	}
	q.group = q.group[:0]
}

// These are limits for QDM2.
const (
	qdm2Units     = 0x80  // The number of different units in a packet.
	qdm2LargeUnit = 0x800 // The largest size of a unit.
)

// qdm2Unpacker receives QDM2. The stream has the configuration of the codec.
type qdm2Unpacker struct {
	*Receiver
	kind      int // The type of the blocks.
	size      int // The size of each media packet.
	perBlock  int // The number of RTP packets for the next blocks.
	collected int // The number of RTP packets that arrived for them.
	units     [qdm2Units][]byte
}

// newQDM2Unpacker makes a [qdm2Unpacker].
//
// Parameters:
//   - r: the receiver.
func newQDM2Unpacker(r *Receiver) (unpacker, error) { return &qdm2Unpacker{Receiver: r}, nil }

// clearUnits removes the units that wait.
func (q *qdm2Unpacker) clearUnits() {
	q.collected = 0
	for i := range q.units {
		q.units[i] = q.units[i][:0]
	}
}

// readConfiguration reads the configuration of the codec. It is a list of items with a size and a type.
//
// Parameters:
//   - data: the data after the marker.
//
// The result is the data after the configuration.
func (q *qdm2Unpacker) readConfiguration(data []byte) ([]byte, error) {
	const last, unitCount, blockType, header = 0, 2, 3, 4
	least := map[byte]int{unitCount: 3, blockType: 4, header: 30}
	for len(data) >= 2 {
		size, kind := int(data[0]), data[1]
		if size < max(2, least[kind]) || size > len(data) || kind > header {
			return nil, errSize
		}
		item := data[:size]
		data = data[size:]
		switch kind {
		case last:
			return data, nil
		case unitCount:
			q.perBlock = int(item[2])
		case blockType:
			q.kind = int(binary.BigEndian.Uint16(item[2:]))
		case header:
			size := binary.BigEndian.Uint32(item[26:])
			if size > qdm2LargeUnit {
				return nil, errSize
			}
			q.size = int(size)
			// The decoder needs the headers of a QuickTime file.
			b := append([]byte{0, 0, 0, 12}, "frmaQDM2"...)
			b = append(binary.BigEndian.AppendUint32(b, uint32(6+len(item))), "QDCA"...)
			b = append(b, item[2:]...)
			q.Stream.Extradata = append(b, 0, 0, 0, 8, 0, 0, 0, 0)
		}
	}
	return nil, errShort
}

// unpack implements [unpacker].
func (q *qdm2Unpacker) unpack(a *arrival) error {
	const configuration = 0xFF
	data := a.data
	if len(data) < 2 {
		return errShort
	}
	if data[0] == configuration {
		q.clearUnits()
		var err error
		if data, err = q.readConfiguration(data[1:]); err != nil {
			return err
		}
		q.Stream.ID = "qdm2"
		q.Stream.Changed()
	}
	if q.Stream.ID == avcodec.None {
		return nil
	}
	for len(data) >= 4 {
		rest, err := q.readUnit(data)
		if err != nil {
			return err
		}
		data = rest
	}
	if q.collected++; q.collected < q.perBlock {
		return nil
	}
	q.collected = 0
	for i := range q.units {
		if len(q.units[i]) > 0 {
			err := q.sendBlock(q.units[i])
			if q.units[i] = q.units[i][:0]; err != nil {
				return err
			}
		}
	}
	return nil
}

// readUnit adds the first unit in the data to the units with the same number.
//
// Parameters:
//   - data: the data. It must have a minimum of 4 bytes.
//
// The result is the data after the unit.
func (q *qdm2Unpacker) readUnit(data []byte) ([]byte, error) {
	const isLong, isExtended = 0x80, 0x7F
	index, kind, size, header := int(data[0]), data[1], int(data[2]), 3
	if kind&isLong != 0 {
		size, header = int(binary.BigEndian.Uint16(data[2:])), 4
	}
	if kind&^isLong == isExtended {
		header++
	}
	if index >= qdm2Units || header+size > len(data) {
		return nil, errSize
	}
	unit := &q.units[index]
	*unit = append(*unit, data[1:min(header+size, 1+qdm2LargeUnit-len(*unit))]...)
	return data[header+size:], nil
}

// sendBlock makes a media packet from the units with the same number.
//
// Parameters:
//   - data: the units.
func (q *qdm2Unpacker) sendBlock(data []byte) error {
	block := make([]byte, 0, q.size+8)
	if len(data) > 0xFF {
		block = binary.BigEndian.AppendUint16(append(block, byte(q.kind|0x80)), uint16(len(data)))
	} else {
		block = append(block, byte(q.kind), byte(len(data)))
	}
	checksum := len(block)
	hasChecksum := q.kind == 2 || q.kind == 4
	if hasChecksum {
		block = append(block, 0, 0)
	}
	if len(block) > q.size {
		return errSize
	}
	block = append(block, data[:min(len(data), q.size-len(block))]...)
	block = append(block, make([]byte, q.size-len(block))...)
	if hasChecksum {
		sum := uint16(0)
		for _, b := range block {
			sum += uint16(b)
		}
		binary.BigEndian.PutUint16(block[checksum:], sum)
	}
	q.emit(block)
	return nil
}

// svq3Unpacker receives Sorenson Video 3. The stream has the configuration of the codec.
type svq3Unpacker struct {
	*Receiver
	assembly
}

// newSVQ3Unpacker makes an [svq3Unpacker].
//
// Parameters:
//   - r: the receiver.
func newSVQ3Unpacker(r *Receiver) (unpacker, error) { return &svq3Unpacker{Receiver: r}, nil }

// unpack implements [unpacker].
func (s *svq3Unpacker) unpack(a *arrival) error {
	const isConfiguration, isFirst, isLast = 0x40, 0x20, 0x10
	if len(a.data) < 2 {
		return errShort
	}
	flags, data := a.data[0], a.data[2:]
	if flags&isConfiguration != 0 {
		if len(data) < 2 {
			return errShort
		}
		header := binary.BigEndian.AppendUint32([]byte("SEQH"), uint32(len(data)))
		s.Stream.Extradata = append(header, data...)
		s.Stream.ID = "svq3"
		s.Stream.Changed()
		return nil
	}
	if flags&isFirst != 0 {
		s.start(a.time)
	}
	if !s.open {
		return errNoStart
	}
	s.data = append(s.data, data...)
	if flags&isLast != 0 {
		moment := s.time
		s.emitAt(moment, true, s.close())
	}
	return nil
}
