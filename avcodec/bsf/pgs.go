// Bitstream filter that puts the segments of PGS subtitles together
// Copyright (c) 2020 John Stebbins <jstebbins.hb@gmail.com>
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

// Ported to Go from libavcodec/bsf/pgs_frame_merge.c in FFmpeg 9.1.

package bsf

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "pgs_frame_merge", Codecs: []avcodec.ID{avcodec.PGSSubtitle},
		New: func(*avcodec.BitstreamFormat, *avutil.Options) (avcodec.BitstreamFilter, error) {
			return &pgsMerger{}, nil
		},
	})
}

// These are types of the segments in PGS subtitles.
const (
	pgsPresentation = 0x16 // The first segment of a display set.
	pgsEnd          = 0x80 // The last segment of a display set.
)

// pgsMerger puts all segments of a display set in one packet. Some containers have a packet for each segment.
type pgsMerger struct {
	set          []byte          // The segments of the display set that is not complete.
	properties   *avcodec.Packet // The properties of the packet with the presentation segment. It can be nil.
	presentation bool            // The set has a presentation segment.
	key          bool
}

// Filter implements [avcodec.BitstreamFilter].
func (m *pgsMerger) Filter(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	if p == nil {
		if len(m.set) == 0 {
			return nil
		}
		return m.emitSet(true, emit) // The last set is not complete.
	}
	data := p.Data
	for len(data) > 0 {
		size, end, presentation := m.scan(data)
		if end && len(m.set) == 0 && size == len(data) {
			// The packet, or its last part, is a full set. A copy is not necessary.
			p.Data, p.Key, p.Corrupt = data, m.key, p.Corrupt || !m.presentation
			m.presentation, m.key = false, false
			return emit(p)
		}
		damaged := !end && size != len(data)
		if damaged {
			size = len(data) // Send all available data.
		}
		if presentation {
			m.releaseProperties()
			m.properties = p.Share()
			m.properties.SetBuffer(nil, nil) // The set has a copy of the data.
			m.properties.Key = false
		}
		m.set = append(m.set, data[:size]...)
		data = data[size:]
		if end || damaged {
			if err := m.emitSet(damaged, emit); err != nil {
				return err
			}
		}
	}
	return nil
}

// scan reads the segments at the start of the data until the end of the display set.
//
// Parameters:
//   - data: the segments.
//
// The results are the size of the correct segments, true if the last one is the end of the set, and true if there is
// a presentation segment.
func (m *pgsMerger) scan(data []byte) (size int, end, presentation bool) {
	const header, shortestPresentation, state = 3, 11, 10
	for size+header <= len(data) {
		segment := data[size:]
		length := int(binary.BigEndian.Uint16(segment[1:])) + header
		if length > len(segment) {
			break // A segment must not continue in the next packet.
		}
		if segment[0] == pgsPresentation {
			if m.presentation || length < shortestPresentation {
				break // There can be only one in a set.
			}
			m.presentation, presentation = true, true
			m.key = segment[state]&0xC0 != 0
		}
		size += length
		if segment[0] == pgsEnd {
			return size, true, presentation
		}
	}
	return size, false, presentation
}

// emitSet sends the display set.
//
// Parameters:
//   - damaged: true if the set is not complete.
//   - emit: gets the packet.
func (m *pgsMerger) emitSet(damaged bool, emit func(*avcodec.Packet) error) error {
	p := m.properties
	if p == nil {
		p = &avcodec.Packet{PTS: avutil.NoTimestamp, DTS: avutil.NoTimestamp, Position: -1}
	}
	p.SetBuffer(nil, m.set)
	p.Key, p.Corrupt = p.Key || m.key, p.Corrupt || damaged || !m.presentation
	*m = pgsMerger{}
	defer p.Release()
	return emit(p)
}

// Flush implements [avcodec.Flusher].
func (m *pgsMerger) Flush() {
	m.releaseProperties()
	*m = pgsMerger{}
}

// releaseProperties releases the packet with the properties.
func (m *pgsMerger) releaseProperties() {
	if m.properties != nil {
		m.properties.Release()
	}
}
