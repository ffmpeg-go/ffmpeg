// The PES packets that the muxer writes
// Copyright (c) 2003 Fabrice Bellard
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

// Ported to Go from libavformat/mpegtsenc.c in FFmpeg 9.1.

package mpegts

import (
	"encoding/binary"
	"errors"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/opus"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// opusRate is the sample rate of the times in an Opus stream.
const opusRate = opus.SampleRate

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	s := m.streams[p.Stream]
	pts, dts := p.PTS, p.DTS
	if !m.hasStart && dts != avutil.NoTimestamp {
		m.startClock += dts * clockDivider
		m.hasStart = true
	}
	if !m.keepTimes {
		if pts != avutil.NoTimestamp {
			pts += 2 * m.delay
		}
		if dts != avutil.NoTimestamp {
			dts += 2 * m.delay
		}
	}
	if !s.started && (pts == avutil.NoTimestamp || dts == avutil.NoTimestamp) {
		return errors.New("the first packet of a stream must have times")
	}
	data, samples, err := m.convert(s, p)
	if err != nil {
		return err
	}
	s.started = true
	kind := -1 // The type of the data in the header of the packet.
	if side := p.SideData.Get(avcodec.SideMPEGTSStreamID); len(side) > 0 {
		kind = int(side[0])
	}
	if m.disc && s.ID == "pcm_bluray" {
		m.writePES(s, data, pts, dts, p.Key, kind)
		return m.out.Writer.Err()
	}

	// Put several small audio packets into one PES packet.
	const mostSamples = opusRate * 120 / 1000
	isLate := dts != avutil.NoTimestamp && s.dts != avutil.NoTimestamp && dts-s.dts >= m.delay/2
	if len(s.payload)+len(data) > m.payloadSize || isLate || s.opusSamples+samples >= mostSamples {
		m.writeAudio(s, kind)
	}
	if s.Type != avcodec.Audio || len(data) > m.payloadSize {
		m.writePES(s, data, pts, dts, p.Key, kind)
		return m.out.Writer.Err()
	}
	if len(s.payload) == 0 {
		s.pts, s.dts, s.key = pts, dts, p.Key
	}
	s.payload = append(s.payload, data...)
	s.opusSamples += samples
	return m.out.Writer.Err()
}

// writeAudio writes the audio packets that wait.
//
// Parameters:
//   - s: the stream.
//   - kind: refer to writePES.
func (m *muxer) writeAudio(s *muxStream, kind int) {
	if len(s.payload) > 0 {
		m.writePES(s, s.payload, s.pts, s.dts, s.key, kind)
	}
	s.payload, s.opusSamples = s.payload[:0], 0
}

// kindOfData returns the type of the data in the header of a PES packet.
//
// Parameters:
//   - s: the stream.
//   - kind: the type that the packet has, or -1.
func (m *muxer) kindOfData(s *muxStream, kind int) byte {
	switch s.Type {
	case avcodec.Video:
		if s.ID == "dirac" {
			return streamExtended
		}
		return streamVideo
	case avcodec.Audio:
		switch {
		case s.ID == avcodec.MP2 || s.ID == avcodec.MP3 || s.ID == avcodec.AAC:
			return streamAudio
		case s.ID == avcodec.AC3 && m.disc:
			return streamExtended
		}
	case avcodec.Data:
		if s.ID == "timed_id3" {
			return streamPrivate1
		}
		if kind < 0 {
			return streamMetadata
		}
		return byte(kind)
	}
	return streamPrivate1
}

// hasShortHeader tells if the header of a PES packet has only the length.
//
// Parameters:
//   - kind: the type of the data.
func hasShortHeader(kind byte) bool {
	switch kind {
	case streamProgramMap, streamPadding, streamPrivate2, streamECM, streamEMM, streamProgramDirectory, streamDSMCC, streamTypeE:
		return true
	}
	return false
}

// appendTime adds a time to the header of a PES packet.
//
// Parameters:
//   - dst: the header.
//   - prefix: the 4 bits before the time.
//   - time: the time.
func appendTime(dst []byte, prefix byte, time int64) []byte {
	return append(dst, prefix<<4|byte(time>>29)&0x0E|1, byte(time>>22), byte(time>>14)|1, byte(time>>7), byte(time<<1)|1)
}

// header makes the header of a PES packet.
//
// Parameters:
//   - s: the stream.
//   - kind: the type of the data.
//   - size: the number of bytes after the header.
//   - pts, dts: the times.
func (m *muxer) header(s *muxStream, kind byte, size int, pts, dts int64) []byte {
	header := append(make([]byte, 0, 64), 0, 0, 1, kind)
	if hasShortHeader(kind) {
		return binary.BigEndian.AppendUint16(header, uint16(size))
	}
	const (
		hasPTS, hasDTS, hasExtension = 0x80, 0x40, 0x01
		aligned                      = 0x04 // The data starts at the start of a unit.
	)
	first, flags := byte(0x80), byte(0)
	var fields []byte
	if pts != avutil.NoTimestamp {
		flags |= hasPTS
		if dts != avutil.NoTimestamp && dts != pts {
			flags |= hasDTS
		}
		fields = appendTime(fields, flags>>6, pts)
		if flags&hasDTS != 0 {
			fields = appendTime(fields, 1, dts)
		}
	}
	extension := byte(0) // The additional type of the data.
	switch {
	case s.ID == "dirac":
		extension = 0x60
	case s.ID == avcodec.AC3 && m.disc:
		extension = 0x71
	}
	if extension != 0 {
		flags |= hasExtension
		fields = append(fields, 1, 0x81, extension)
	}
	if s.ID == avcodec.DVBTeletext {
		const teletextFields = 0x24
		start := len(fields)
		fields = slices.Grow(fields, teletextFields)[:teletextFields]
		fill(fields[start:])
	}
	if s.Type == avcodec.Subtitle || s.Type == avcodec.Data {
		first |= aligned
	}
	length := 3 + len(fields) + size
	if length > 0xFFFF || m.omitLength && s.Type == avcodec.Video {
		length = 0
	}
	header = binary.BigEndian.AppendUint16(header, uint16(length))
	return append(append(header, first, flags, byte(len(fields))), fields...)
}

// writePES writes the transport packets with one PES packet.
//
// Parameters:
//   - s: the stream.
//   - data: the contents.
//   - pts, dts: the times.
//   - key: true if a decoder can start at this packet.
//   - kind: the type of the data in the header, or -1 to use the usual type.
func (m *muxer) writePES(s *muxStream, data []byte, pts, dts int64, key bool, kind int) {
	if len(data) == 0 {
		s.lastKey = key
		return
	}
	if s.ID == avcodec.DVBSubtitle {
		data = slices.Concat([]byte{0x20, 0x00}, data, []byte{0xFF}) // These bytes are only in a transport stream.
	}
	markKey := key && pts != avutil.NoTimestamp && m.flags&flagNoRandomAccess == 0 && s.ID != avcodec.DVBTeletext
	allTables := m.flags&flagResendTables != 0
	m.flags &^= flagResendTables
	programTables := allTables || s.Type == avcodec.Video && (key && !s.lastKey || m.flags&flagTablesAtFrames != 0)
	s.lastKey = key

	for isStart := true; len(data) > 0; {
		now := int64(avutil.NoTimestamp)
		if m.rate > 1 {
			now = m.time()
		} else if dts != avutil.NoTimestamp {
			now = (dts - m.delay) * clockDivider
		}
		m.writeTables(programTables, allTables, now)
		programTables, allTables = false, false

		withClock, wait := false, false
		if m.rate > 1 {
			if now, withClock, wait = m.schedule(s, dts); wait {
				continue
			}
		} else if isStart && now != avutil.NoTimestamp {
			if m.clockPID >= 0 {
				if m.ownClock.due(now) {
					m.writeClock(&line{pid: m.clockPID})
				}
			} else if s.clock.period != 0 {
				withClock = s.clock.due(now)
			}
		}

		var header []byte
		flags := byte(0)
		if s.discontinuity {
			flags |= 0x80
			s.discontinuity = false
		}
		if isStart {
			if markKey {
				flags |= 0x40
				withClock = withClock || s.clock.period != 0 && m.clockPID < 0
			}
			number := m.kindOfData(s, kind)
			if s.ID == "klv" && kind == streamPrivate1 { // This type of the codec has no times.
				pts, dts = avutil.NoTimestamp, avutil.NoTimestamp
			}
			header = m.header(s, number, len(data), pts, dts)
		}
		if withClock {
			flags |= 0x10
		}
		data = data[m.writePayload(s, flags, now, header, data):]
		isStart = false
	}
}

// schedule writes the clocks of all streams at the correct time in a file with a constant bit rate. If the decoding time is
// too far in the future, it writes a packet without contents.
//
// Parameters:
//   - s: the stream of the next packet.
//   - dts: the decoding time of the next packet.
//
// The results are the present time, whether the next packet must contain a clock, and whether the function wrote a packet to
// wait.
func (m *muxer) schedule(s *muxStream, dts int64) (now int64, withClock, wait bool) {
	now = m.time()
	if m.clockPID >= 0 {
		if m.ownClock.due(now) {
			m.writeClock(&line{pid: m.clockPID})
			now = m.time()
		}
	} else if now >= m.nextClock {
		m.nextClock = 1<<63 - 1
		for i := range m.streams {
			// The present stream is the last one, because its packet can contain the clock.
			other := m.streams[i]
			if i >= s.Index {
				other = m.streams[s.Index+(i+1-s.Index)%(len(m.streams)-s.Index)]
			}
			if other.clock.period == 0 {
				continue
			}
			if other.clock.due(now) {
				if other == s {
					withClock = true
				} else {
					m.writeClock(&other.line)
					now = m.time()
				}
			}
			m.nextClock = min(m.nextClock, other.clock.next())
		}
	}
	if dts == avutil.NoTimestamp || dts-now/clockDivider <= m.delay {
		return now, withClock, false
	}
	switch {
	case m.clockPID >= 0 && m.ownClock.due(m.time()):
		m.writeClock(&line{pid: m.clockPID})
	case withClock:
		m.writeClock(&s.line)
	default:
		m.writeNull()
	}
	return now, false, true
}

// writeClock writes a packet that contains only the clock.
//
// Parameters:
//   - l: the number and the counter of the packet. The counter does not change.
func (m *muxer) writeClock(l *line) {
	p := &m.packet
	const adaptationOnly = 0x20
	flags := byte(0x10)
	if l.discontinuity {
		flags |= 0x80
		l.discontinuity = false
	}
	rest := append(p[:0], syncByte, byte(l.pid>>8), byte(l.pid), adaptationOnly|l.counter, packetSize-5, flags)
	rest = appendClock(rest, m.time())
	fill(p[len(rest):])
	m.send(p)
}

// appendClock adds a clock to a packet.
//
// Parameters:
//   - dst: the packet.
//   - clock: the clock in units of 27 MHz.
func appendClock(dst []byte, clock int64) []byte {
	high, low := clock/clockDivider, clock%clockDivider
	return append(dst, byte(high>>25), byte(high>>17), byte(high>>9), byte(high>>1), byte(high<<7)|byte(low>>8)|0x7E, byte(low))
}

// writePayload writes one packet with a part of a PES packet. If the data does not fill the packet, the function increases
// the size of the field before the data.
//
// Parameters:
//   - s: the stream.
//   - flags: the flags in the adaptation field. The field is only necessary if one of them is set.
//   - clock: the clock. The packet contains it if flags has the bit 0x10.
//   - header: the header of the PES packet, or an empty slice.
//   - data: the rest of the PES packet.
//
// The function returns the number of bytes of data that it used.
func (m *muxer) writePayload(s *muxStream, flags byte, clock int64, header, data []byte) int {
	p := &m.packet
	const headerSize = 4
	s.counter = (s.counter + 1) & 15
	packet := append(p[:0], syncByte, byte(s.pid>>8), byte(s.pid), 0x10|s.counter)
	if header != nil {
		p[1] |= 0x40
	}
	if m.disc && s.ID == avcodec.AC3 {
		p[1] |= 0x20 // These packets have a higher priority.
	}
	if flags != 0 {
		packet = append(packet, 1, flags)
		if flags&0x10 != 0 {
			packet = appendClock(packet, clock)
		}
	}
	used := min(packetSize-len(packet)-len(header), len(data))
	start := packetSize - used - len(header)
	if start > headerSize {
		p[3] |= 0x20
		p[headerSize] = byte(start - headerSize - 1)
		if len(packet) == headerSize {
			packet = append(packet, p[headerSize])
			if len(packet) < start {
				packet = append(packet, 0)
			}
		}
		fill(p[len(packet):start])
	}
	copy(p[start:], header)
	copy(p[packetSize-used:], data)
	m.send(p)
	return used
}
