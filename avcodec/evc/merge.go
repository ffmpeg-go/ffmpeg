// Bitstream filter evc_frame_merge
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

// Ported to Go from libavcodec/bsf/evc_frame_merge.c in FFmpeg 9.1.

package evc

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "evc_frame_merge", Codecs: []avcodec.ID{avcodec.EVC},
		New: func(*avcodec.BitstreamFormat, *avutil.Options) (avcodec.BitstreamFilter, error) {
			return &merger{}, nil
		},
	})
}

// profileBaseline is the profile in which each picture has one slice.
const profileBaseline = 0

// merger makes one packet from all units of a picture.
type merger struct {
	reader
	data   []byte          // The units of the picture that is not complete.
	packet *avcodec.Packet // It gives the times and the position to the picture. It is nil if there is none.
}

// Filter implements [avcodec.BitstreamFilter].
func (m *merger) Filter(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	if p == nil {
		if len(m.data) == 0 {
			return nil
		}
		return m.send(emit)
	}
	// Usually one packet of a picture has a time. If there is none, the first packet gives the position.
	if m.packet == nil || p.PTS != avutil.NoTimestamp && m.packet.PTS == avutil.NoTimestamp {
		if m.packet != nil {
			m.packet.Release()
		}
		m.packet = p.Share()
	}
	for rest := p.Data; len(rest) > 0; {
		before := rest
		var unit []byte
		if unit, rest = nextUnit(rest); unit == nil {
			m.Flush()
			return invalid("size of a unit")
		}
		h, kind, err := m.read(unit)
		if err != nil {
			m.Flush()
			return err
		}
		m.data = append(m.data, before[:len(before)-len(rest)]...)
		if h != nil && m.isEnd(h, kind) {
			if err := m.send(emit); err != nil {
				return err
			}
		}
	}
	return nil
}

// isEnd tells if a slice is the last unit of its packet.
//
// Parameters:
//   - h: the header of the slice.
//   - kind: the type of the unit.
func (m *merger) isEnd(h *slice, kind int) bool {
	return h.sps.Profile == profileBaseline || kind == UnitKeySlice || m.order.position != m.order.previous
}

// send emits the packet with the units of a picture.
//
// Parameters:
//   - emit: gets the packet.
func (m *merger) send(emit func(*avcodec.Packet) error) error {
	p := m.packet
	if p == nil { // The packet before this one had a part of this picture, and it gave its times to a different picture.
		p = &avcodec.Packet{PTS: avutil.NoTimestamp, DTS: avutil.NoTimestamp, Position: -1}
	}
	p.SetBuffer(nil, m.data)
	m.packet, m.data = nil, nil
	defer p.Release()
	return emit(p)
}

// Flush implements [avcodec.Flusher]. It keeps the parameter sets, because they can be only at the start of the stream.
func (m *merger) Flush() {
	if m.packet != nil {
		m.packet.Release()
	}
	m.packet, m.data = nil, nil
}
