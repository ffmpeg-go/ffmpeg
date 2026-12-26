// TrueHD in IEC 61937
// Copyright (c) 2009 Bartlomiej Wolowiec
// Copyright (c) 2010, 2020 Anssi Hannula
// Copyright (c) 2010 Carl Eugen Hoyos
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

// Ported to Go from libavformat/spdifenc.c in FFmpeg 9.1.

package spdif

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	matPeriod   = 61440 // The distance between two bursts.
	matSize     = 61424 // The number of bytes in a MAT frame.
	matPending  = 5     // The largest number of complete MAT frames that wait for their burst.
	unitSpacing = 2560  // The usual number of bytes in a MAT frame for each TrueHD frame. All sample rates have the same number.
)

// matCodes contains the bytes that each MAT frame has at fixed positions.
var matCodes = [3]struct {
	position int
	bytes    string
}{
	{0, "\x07\x9E\x00\x03\x84\x01\x01\x01\x80\x00\x56\xA5\x3B\xF4\x81\x83\x49\x80\x77\xE0"},
	{30708, "\xC3\xC1\x42\x49\x3B\xFA\x82\x83\x49\x80\x77\xE0"},
	{matSize - 16, "\xC3\xC2\xC0\xC4\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x97\x11"},
}

// losslessMaker makes bursts for TrueHD and MLP. It puts the packets in larger units with the name MAT frame. The time of a
// packet gives its position. Thus there can be zeros between two packets.
type losslessMaker struct {
	frame   []byte   // The present MAT frame.
	pending [][]byte // The complete MAT frames.
	warn    func(string)

	samples    int    // The number of samples in a packet.
	lastInput  uint16 // The input time of the last packet.
	lastSize   int    // The number of bytes that the last packet used in the MAT frame, together with the fixed bytes.
	output     uint16 // The output time of the present packet.
	hasOutput  bool
	difference int // The usual difference between the output time and the input time.
}

// make implements burstMaker.
func (m *losslessMaker) make(b *burst) error {
	if len(b.data) < 10 {
		return errShort
	}
	unit, err := parseUnit(b.data)
	if err != nil {
		return err
	}
	if unit.samples > 0 {
		m.samples = unit.samples
	}
	if m.samples == 0 {
		return fmt.Errorf("the TrueHD stream does not start with a synchronization: %w", avutil.ErrInvalidData)
	}
	if err := m.add(b.data, m.padding(&unit)); err != nil {
		return err
	}
	m.lastInput = unit.input
	if len(m.pending) > 0 {
		b.kind, b.period, b.data, b.length = typeTrueHD, matPeriod, m.pending[0], matSize
		m.pending = m.pending[:copy(m.pending, m.pending[1:])]
	}
	return nil
}

// padding returns the number of zeros before a packet, and keeps its times.
//
// Parameters:
//   - unit: the information about the packet.
func (m *losslessMaker) padding(unit *accessUnit) (padding int) {
	const most = 2 * matSize
	bytesPerSample, samples := unitSpacing/m.samples, uint16(m.samples)
	m.output += samples
	isJump := unit.hasOutput && m.hasOutput && unit.output != m.output
	if isJump {
		// The stream continues with a different relation between the times. The difference between the relations gives the zeros.
		padding = (m.difference - int(int16(unit.output-samples-unit.input))) * bytesPerSample
		if m.lastSize > 0 {
			padding += unitSpacing - m.lastSize
		}
		if padding < 0 || padding > most {
			m.warn(fmt.Sprintf("unusual change of the TrueHD output time from %d to %d", m.output, unit.output))
			padding = 0
		}
	} else if m.lastSize > 0 {
		padding = int(unit.input-m.lastInput)*unitSpacing/m.samples - m.lastSize
		if padding < 0 || padding > most {
			m.warn(fmt.Sprintf("unusual TrueHD times %d and %d", m.lastInput, unit.input))
			padding = 0
		}
	}
	if unit.hasOutput {
		m.output, m.hasOutput = unit.output, true
	}
	if m.hasOutput {
		m.difference = int(int16(m.output - samples - unit.input))
	}
	return padding
}

// add puts zeros and a packet in the MAT frames, and sets the field lastSize.
//
// Parameters:
//   - data: the packet.
//   - padding: the number of zeros.
func (m *losslessMaker) add(data []byte, padding int) error {
	m.lastSize = len(data)
	next := 0
	for len(m.frame) > matCodes[next].position {
		next++
	}
	for padding > 0 || len(data) > 0 || len(m.frame) == matCodes[next].position {
		if code := &matCodes[next]; len(m.frame) == code.position {
			m.frame = append(m.frame, code.bytes...)
			size := len(code.bytes)
			if next++; next == len(matCodes) {
				if len(m.pending) == matPending {
					return fmt.Errorf("too many complete MAT frames: %w", avutil.ErrInvalidData)
				}
				next = 0
				m.pending = append(m.pending, m.frame)
				m.frame = make([]byte, 0, matSize)
				size += matPeriod - matSize
			}
			// The fixed bytes replace zeros. The other fixed bytes are a part of the packet.
			replaced := min(padding, size)
			padding -= replaced
			m.lastSize += size - replaced
		}
		space := matCodes[next].position - len(m.frame)
		count := min(padding, space)
		m.frame = append(m.frame, make([]byte, count)...)
		if padding -= count; padding > 0 {
			continue
		}
		count = min(len(data), space-count)
		m.frame = append(m.frame, data[:count]...)
		data = data[count:]
	}
	return nil
}

// accessUnit is the information about a TrueHD or MLP packet.
type accessUnit struct {
	input     uint16 // The time when a decoder gets the packet, in samples.
	output    uint16 // The time when a decoder shows the packet.
	hasOutput bool
	samples   int // The number of samples. It is zero if the packet does not contain it.
}

// parseUnit reads the information about a packet.
//
// Parameters:
//   - data: the packet. It has 10 bytes or more.
func parseUnit(data []byte) (unit accessUnit, err error) {
	unit.input = binary.BigEndian.Uint16(data[2:])
	data = data[4:]
	if string(data[:3]) != "\xF8\x72\x6F" {
		return unit, nil // Only some packets have the header with the sample rate.
	}
	var rate byte
	switch data[3] {
	case 0xBA: // TrueHD
		rate = data[4] >> 4
	case 0xBB: // MLP
		rate = data[5] >> 4
	default:
		return unit, fmt.Errorf("unknown type of the TrueHD stream: %w", avutil.ErrInvalidData)
	}
	unit.samples = 40 << (rate & 3)
	if len(data) < 27 {
		return unit, nil
	}
	size := 28
	if data[3] == 0xBA && data[25]&1 != 0 {
		size += 2 + int(data[26]>>4)*2 // The header has an extension.
	}
	if size > len(data) {
		return unit, nil
	}

	// The first substream can start with the output time. A list of all substreams is before it.
	r := bitio.NewReader(data[size:])
	substreams := data[16] >> 4
	for range substreams {
		hasExtra := r.Flag()
		if r.Skip(15); hasExtra {
			r.Skip(16)
		}
	}
	const syncWord = 0x31EA >> 1
	hasRestart := substreams > 0 && r.Left() >= 2 && r.Bits(2) == 3
	if !hasRestart || r.Left() < 30 || r.Bits(13) != syncWord {
		return unit, nil
	}
	r.Skip(1) // The type of the noise.
	unit.output, unit.hasOutput = uint16(r.Bits(16)), true
	return unit, nil
}
