// Merger for LCEVC packets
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

// Ported to Go from libavcodec/bsf/lcevc_merge.c and libavcodec/bsf/packetsync.c in FFmpeg 9.1.

package lcevc

import (
	"bytes"
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Merger adds the data of an LCEVC stream to the packets of its base stream. A decoder then gets the two parts of a picture
// together. This is the filter lcevc_merge of FFmpeg, which has two inputs.
//
// Each base packet gets the last enhancement packet that does not have a later time. Thus the merger keeps a base packet until it
// knows the next enhancement packet.
type Merger struct {
	sizeBytes              int // The number of bytes in the size before each unit, or 0 if the units have start codes.
	baseTime, enhancedTime avutil.Rational
	base, enhancements     []*avcodec.Packet // The packets that wait.
	current                *avcodec.Packet   // The enhancement packet that applies now, or nil.
	isEnded                bool              // There are no more enhancement packets.
}

// NewMerger makes a merger.
//
// Parameters:
//   - extradata: the global header of the enhancement stream.
//   - base, enhancement: the time bases of the two streams.
func NewMerger(extradata []byte, base, enhancement avutil.Rational) *Merger {
	m := &Merger{baseTime: base, enhancedTime: enhancement}
	if len(extradata) > 4 && extradata[0] != 0 { // This is a configuration record, and not a unit with a start code.
		m.sizeBytes = int(extradata[4]>>6) + 1
	}
	return m
}

// AddEnhancement adds a packet of the enhancement stream.
//
// Parameters:
//   - p: the packet. The merger makes its own reference.
//   - emit: gets the base packets that are complete.
func (m *Merger) AddEnhancement(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	p = p.Share()
	p.PTS = avutil.RescaleTime(p.PTS, m.enhancedTime, m.baseTime)
	m.enhancements = append(m.enhancements, p)
	return m.send(emit)
}

// AddBase adds a packet of the base stream.
//
// Parameters:
//   - p: the packet. The merger makes its own reference.
//   - emit: gets the base packets that are complete.
func (m *Merger) AddBase(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	m.base = append(m.base, p.Share())
	return m.send(emit)
}

// End sends all base packets that wait, and prepares the merger for a new start of the streams.
//
// Parameters:
//   - emit: gets the base packets.
func (m *Merger) End(emit func(*avcodec.Packet) error) error {
	m.isEnded = true
	err := m.send(emit)
	m.Flush()
	return err
}

// Flush implements [avcodec.Flusher].
func (m *Merger) Flush() {
	for _, p := range append(m.base, m.enhancements...) {
		p.Release()
	}
	m.replace(nil)
	m.base, m.enhancements, m.isEnded = nil, nil, false
}

// replace changes the enhancement packet that applies now.
//
// Parameters:
//   - p: the new packet, or nil.
func (m *Merger) replace(p *avcodec.Packet) {
	if m.current != nil {
		m.current.Release()
	}
	m.current = p
}

// send emits the base packets for which the merger knows the enhancement.
//
// Parameters:
//   - emit: gets the packets.
func (m *Merger) send(emit func(*avcodec.Packet) error) error {
	for len(m.base) > 0 {
		p := m.base[0]
		switch {
		case len(m.enhancements) > 0:
			if next := m.enhancements[0]; next.PTS <= p.PTS {
				m.enhancements = m.enhancements[1:]
				m.replace(next)
				if next.PTS < p.PTS {
					continue // A later packet can also apply.
				}
			}
		case !m.isEnded:
			return nil
		case m.current != nil && p.PTS > m.current.PTS:
			m.replace(nil) // The last enhancement packet applies only at its own time.
		}
		m.base = m.base[1:]
		if m.current != nil {
			if data, ok := m.withStartCodes(m.current.Data); ok {
				p.SideData.Set(avcodec.SideLCEVC, data)
			}
		}
		err := emit(p)
		p.Release()
		if err != nil {
			return err
		}
	}
	return nil
}

// withStartCodes returns a copy of the units, with start codes. The result ok is false if the sizes of the units are not correct.
//
// Parameters:
//   - data: an enhancement packet.
func (m *Merger) withStartCodes(data []byte) (result []byte, ok bool) {
	if m.sizeBytes == 0 || len(data) <= m.sizeBytes {
		return bytes.Clone(data), true
	}
	for len(data) > 0 {
		if len(data) <= m.sizeBytes {
			return nil, false
		}
		var number [4]byte
		copy(number[4-m.sizeBytes:], data)
		size := binary.BigEndian.Uint32(number[:])
		if data = data[m.sizeBytes:]; size == 0 || size > math.MaxInt32 || int(size) > len(data) {
			return nil, false
		}
		result = append(append(result, 0, 0, 0, 1), data[:size]...)
		data = data[size:]
	}
	return result, true
}
