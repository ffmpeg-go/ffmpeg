// Packets of the streams in transport streams
// Copyright (c) 2002-2003 Fabrice Bellard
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

// Ported to Go from libavformat/mpegts.c in FFmpeg 9.1.

package mpegts

import (
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// timeBase is the unit of the times in PES packets.
var timeBase = avutil.Rational{Num: 1, Den: 90000}

// state is the part of a PES packet that the demuxer reads.
type state int

const (
	skipping     state = iota // Ignore the data before the next start.
	inStart                   // The start code and the size.
	inHeader                  // The flags and the size of the header.
	inHeaderRest              // The times and other optional fields.
	inPayload
)

// These are the sizes of the first parts of a PES packet.
const (
	startSize  = 6
	headerSize = 9
)

// elementary collects the PES packets of one stream.
type elementary struct {
	pid    int
	kind   int              // The type in the table of the program, or zero.
	stream *avformat.Stream // It is nil if the stream is not known yet.
	core   *avformat.Stream // The AC-3 stream that is in the same packets as TrueHD on a Blu-ray disc, or nil.

	state    state
	header   [headerSize + 255]byte
	used     int // The number of bytes in the header, or in the buffer.
	buffer   *avutil.Buffer
	size     int // The size in the header, or zero if it is not known.
	offset   int // The size of the header.
	id       byte
	extended int // The extended number of the stream, or -1.
	corrupt  bool
	position int64 // The position of the first packet.
	pts, dts int64

	layer syncLayer
}

// addStream adds a filter for PES packets.
//
// Parameters:
//   - pid: the number of the packets. It must not have a filter.
func (d *demuxer) addStream(pid int) *filter {
	f := d.addFilter(pid)
	f.stream = &elementary{pid: pid, pts: avutil.NoTimestamp, dts: avutil.NoTimestamp}
	return f
}

// clear discards the data of the present packet.
func (e *elementary) clear() {
	e.pts, e.dts, e.used, e.corrupt = avutil.NoTimestamp, avutil.NoTimestamp, 0, false
	if e.buffer != nil {
		e.buffer.Release()
		e.buffer = nil
	}
}

// setKind selects the codec of a stream.
//
// Parameters:
//   - s: the stream.
//   - e: the packets of the stream.
//   - kind: the type in the table of the program.
//   - registration: the organization that defined the type, or zero.
func (d *demuxer) setKind(s *avformat.Stream, e *elementary, kind int, registration uint32) {
	oldType, oldID := s.Type, s.ID
	s.SetTimeBase(33, 1, int64(timeBase.Den))
	s.Type, s.ID, s.Tag = avcodec.Data, avcodec.None, uint32(kind)
	s.Parsing = avformat.ParseFull
	e.stream, e.kind = s, kind

	standardCodecs.find(s, uint32(kind))
	switch kind {
	case typeMPEG2Audio, typeAAC: // Some programs use an incorrect type.
		s.ProbeCodec(50)
	case typePrivate:
		s.ProbeCodec(avformat.ProbeScoreStreamRetry)
	}
	if s.ID == avcodec.None && (registration == registrationDisc || registration == registrationDiscPR) {
		discCodecs.find(s, uint32(kind))
		if kind == typeDiscTrueHD {
			e.core = d.newStream(e.pid)
			e.core.Type, e.core.ID, e.core.Parsing = avcodec.Audio, avcodec.AC3, avformat.ParseFull
		}
	}
	for _, list := range []codecs{otherCodecs, encryptedCodecs} {
		if s.ID == avcodec.None {
			list.find(s, uint32(kind))
		}
	}
	if s.ID == avcodec.None {
		s.ID, s.Type = oldID, oldType
	}
	const low = avformat.ProbeScoreStreamRetry / 5
	if kind == typePrivate && s.CanProbe() && (s.ID == avcodec.None || s.ProbeScore() > 0 && s.ProbeScore() < low) {
		s.Type, s.ID = avcodec.Data, avcodec.BinaryData
		s.ProbeCodec(low)
	}
	s.Changed()
}

// emit moves the data of a stream to the packet for the program.
//
// Parameters:
//   - e: the stream.
func (d *demuxer) emit(e *elementary) error {
	p := d.out
	p.Release()
	data := e.buffer.Data[:e.used]
	if e.size != 0 && e.offset+e.used != e.size+startSize {
		d.in.Warn("PES packet size mismatch")
		e.corrupt = true
	}
	// JPEG XS has a header before the picture.
	if e.id == streamPrivate1 && e.kind == typeJPEGXS && len(data) >= 8 && string(data[4:8]) == "jxes" {
		if size := binary.BigEndian.Uint32(data); uint64(size) > uint64(len(data)) {
			d.in.Warn(fmt.Sprintf("Invalid JPEG-XS header size %d > packet size %d", size, len(data)))
			e.corrupt = true
		} else {
			data = data[size:]
		}
	}
	p.SetBuffer(e.buffer, data)
	p.PTS, p.DTS, p.Position, p.Corrupt = e.pts, e.dts, e.position, e.corrupt
	p.Stream = e.stream.Index
	if e.core != nil && e.kind == typeDiscTrueHD && e.extended == 0x76 {
		p.Stream = e.core.Index
	}
	p.SideData.Set(avcodec.SideMPEGTSStreamID, []byte{e.id})
	e.clear()
	if e.stream.ID == "timed_id3" {
		readTimedID3(e.stream, p.Data)
	}
	return nil
}

// readTimedID3 changes the metadata of a stream to the contents of a packet.
//
// Parameters:
//   - s: the stream.
//   - data: the packet, which is an ID3v2 tag.
func readTimedID3(s *avformat.Stream, data []byte) {
	in := &avformat.Input{Reader: avformat.NewMemoryReader(data), Warn: func(string) {}}
	tag := id3.Read(in, "ID3")
	in.Metadata.Merge(&tag.Metadata)
	tag.Apply(in)
	if in.Metadata.Len() == 0 {
		return
	}
	for name, value := range in.Metadata.All() {
		s.Metadata.Set(name, value)
	}
	s.MetadataUpdated = true
}

// push adds the contents of a transport packet to a stream.
//
// Parameters:
//   - e: the stream.
//   - data: the contents.
//   - start: true if a PES packet starts in the data.
//   - position: the position of the transport packet.
func (d *demuxer) push(e *elementary, data []byte, start bool, position int64) error {
	if d.out == nil {
		return nil
	}
	if start {
		if e.state == inPayload && e.used > 0 {
			if err := d.emit(e); err != nil {
				return err
			}
			d.stop = 1
		} else {
			e.clear()
		}
		e.state, e.position = inStart, position
	}
	// fill adds data to the header. The result is true if the header has the necessary size.
	fill := func(size int) bool {
		n := copy(e.header[e.used:size], data)
		data = data[n:]
		e.used += n
		return e.used == size
	}
	for len(data) > 0 {
		switch e.state {
		case skipping:
			return nil
		case inStart:
			if fill(startSize) {
				e.state = d.readStart(e)
			}
		case inHeader:
			if fill(headerSize) {
				e.offset, e.state = int(e.header[8])+headerSize, inHeaderRest
			}
		case inHeaderRest:
			if fill(e.offset) {
				data = d.readHeader(e, data)
				e.state, e.used = inPayload, 0
			}
		case inPayload:
			return d.addPayload(e, data)
		}
	}
	return nil
}

// readStart reads the first 6 bytes of a PES packet.
//
// Parameters:
//   - e: the stream.
//
// The result is the next state.
func (d *demuxer) readStart(e *elementary) state {
	if e.header[0] != 0 || e.header[1] != 0 || e.header[2] != 1 {
		return skipping
	}
	e.id = e.header[3]
	unwanted := func(s *avformat.Stream) bool { return s == nil || s.Discard == avcodec.DiscardAll }
	if e.stream != nil && unwanted(e.stream) && unwanted(e.core) || e.id == streamPadding {
		return skipping
	}
	if e.stream == nil {
		// No program contains the stream. If the program merges the versions, the next table can contain it.
		if d.skipChanges || d.mergeVersions {
			return skipping
		}
		d.setKind(d.newStream(e.pid), e, 0, 0)
	}
	e.size = int(binary.BigEndian.Uint16(e.header[4:]))
	switch e.id {
	case streamProgramMap, streamPrivate2, streamECM, streamEMM, streamProgramDirectory, streamDSMCC, streamTypeE:
		e.offset, e.used = startSize, 0
		return inPayload
	}
	if e.stream.ID == avcodec.None && e.stream.ProbeScore() == 0 {
		e.stream.ProbeCodec(1)
	}
	return inHeader
}

// ReadTime reads the 33 bits of a time in the header of a PES packet.
//
// Parameters:
//   - b: the 5 bytes in the header.
func ReadTime(b []byte) int64 {
	return int64(b[0]&0x0E)<<29 | int64(binary.BigEndian.Uint16(b[1:])>>1)<<15 | int64(binary.BigEndian.Uint16(b[3:])>>1)
}

// readHeader reads the header of a PES packet.
//
// Parameters:
//   - e: the stream.
//   - data: the data after the header.
//
// The result is the data without the additional headers of some codecs.
func (d *demuxer) readHeader(e *elementary, data []byte) []byte {
	flags, next := e.header[7], headerSize
	e.pts, e.dts = avutil.NoTimestamp, avutil.NoTimestamp
	if flags&0x80 != 0 {
		e.pts = ReadTime(e.header[next:])
		e.dts = e.pts
		next += 5
		if flags&0x40 != 0 {
			e.dts = ReadTime(e.header[next:])
			next += 5
		}
	}
	e.extended = -1
	if flags&1 != 0 {
		extension := e.header[next]
		next++
		// Go past the private data, the counter of the packets, and the size of the buffer.
		if extension&0x80 != 0 {
			next += 16
		}
		if extension&0x20 != 0 {
			next += 2
		}
		if extension&0x10 != 0 {
			next += 2
		}
		if extension&0x41 == 1 && next+2 <= e.offset && e.header[next]&0x7F > 0 && e.header[next+1]&0x80 == 0 {
			e.extended = int(e.header[next+1])
		}
	}
	if e.kind == typeSystems && len(data) > 0 {
		size := e.layer.read(e, data)
		e.offset += size
		data = data[min(size, len(data)):]
	}
	const metadataHeader = 5
	if e.kind == typeMetadata && e.id == streamMetadata && e.stream.ID == "klv" && len(data) >= metadataHeader {
		e.offset += metadataHeader
		data = data[metadataHeader:]
	}
	if d.fixTeletext && (e.stream.ID == avcodec.DVBTeletext || e.stream.ID == avcodec.DVBSubtitle) {
		d.correctTimes(e)
	}
	return data
}

// correctTimes compares the times of teletext and subtitles with the clock. Many programs write incorrect times.
//
// Parameters:
//   - e: the stream.
func (d *demuxer) correctTimes(e *elementary) {
	// A decoder has 40.6 ms for teletext, and the clock can have an error of 100 ms.
	const (
		usual   = 3654 + 9000
		longest = 10 * 90000
	)
	for _, p := range d.in.ProgramsWith(e.stream.Index) {
		f := d.clockOf(p)
		if f == nil || f.clock == -1 || f.discard {
			continue
		}
		clock := f.clock / clockDivider
		if s := d.clockStream(p, f); s != nil {
			e.stream.ShareClock(s)
		}
		if e.dts == avutil.NoTimestamp || e.dts < clock {
			e.dts, e.pts = clock, clock
		} else if e.stream.ID == avcodec.DVBTeletext && e.dts > clock+usual || e.stream.ID == avcodec.DVBSubtitle && e.dts > clock+longest {
			e.dts, e.pts = clock+usual, clock+usual
		}
		return
	}
	if e.stream.ID == avcodec.DVBTeletext {
		e.dts, e.pts = avutil.NoTimestamp, avutil.NoTimestamp
	}
}

// clockStream returns the stream that has the clock of a program, or nil.
//
// Parameters:
//   - p: the program.
//   - f: the filter with the clock.
func (d *demuxer) clockStream(p *avformat.Program, f *filter) (found *avformat.Stream) {
	if f.stream != nil {
		return f.stream.stream
	}
	if f.sections != nil {
		return nil
	}
	for _, i := range p.Streams {
		if s := d.in.Streams[i]; s.Type == avcodec.Video {
			found = s
		}
	}
	return found
}

// addPayload adds data to the packet of a stream.
//
// Parameters:
//   - e: the stream.
//   - data: the data.
func (d *demuxer) addPayload(e *elementary, data []byte) error {
	most := d.largest
	if expected := e.size + startSize - e.offset; e.size > 0 && expected > 0 {
		if expected > d.largest {
			e.size = 0
		} else {
			most = expected
		}
	}
	if e.used > 0 && e.used+len(data) > most {
		if err := d.emit(e); err != nil {
			return err
		}
		e.size, most, d.stop = 0, d.largest, 1
	} else if e.used == 0 {
		// Some files have padding after a short packet.
		data = data[:min(len(data), most)]
	}
	if e.buffer == nil {
		e.buffer = avutil.NewBuffer(most)
	}
	e.used += copy(e.buffer.Data[e.used:], data)
	// Return a complete packet immediately. This is important for streams with few packets, such as subtitles.
	if d.stop == 0 && e.size > 0 && e.offset+e.used == e.size+startSize {
		d.stop, e.state = 1, skipping
		return d.emit(e)
	}
	return nil
}

// syncLayer tells how to read the additional header of streams in MPEG-4 systems.
type syncLayer struct {
	hasStart, hasEnd, hasRandomAccess, hasPadding, hasTimes, hasIdle bool

	resolution                                   int // The number of time units in a second.
	timeBits, clockBits, lengthBits, rateBits    int
	priorityBits, unitCounterBits, counterDigits int
}

// read reads the header of a packet.
//
// Parameters:
//   - e: the stream. The function sets its times.
//   - data: the data after the PES header.
//
// The result is the size of the header.
func (l *syncLayer) read(e *elementary, data []byte) int {
	r := bitio.NewReader(data[:min(len(data), 128)])
	flag := func(present bool) bool { return present && r.Flag() }
	start, _ := flag(l.hasStart), flag(l.hasEnd)
	start = start || !l.hasStart && !l.hasEnd
	hasClock, idle, padding := flag(l.clockBits > 0), flag(l.hasIdle), flag(l.hasPadding)
	paddingBits := uint32(0)
	if padding {
		paddingBits = r.Bits(3)
	}
	time := func(present bool, old int64) int64 {
		if !present || r.Left() < l.timeBits {
			return old
		}
		return int64(r.Bits64(l.timeBits))
	}
	if !idle && (!padding || paddingBits != 0) {
		r.Skip(l.counterDigits)
		if flag(l.priorityBits > 0) {
			r.Skip(l.priorityBits)
		}
		if hasClock {
			r.Skip(l.clockBits)
		}
		hasDTS, hasPTS := false, false
		if start {
			flag(l.hasRandomAccess)
			r.Skip(l.unitCounterBits)
			hasDTS, hasPTS = flag(l.hasTimes), flag(l.hasTimes)
		}
		hasRate := flag(l.rateBits > 0)
		e.dts = time(hasDTS, e.dts)
		e.pts = time(hasPTS, e.pts)
		r.Skip(l.lengthBits)
		if hasRate {
			r.Skip(l.rateBits)
		}
	}
	if l.timeBits > 0 && l.resolution > 0 {
		e.stream.SetTimeBase(l.timeBits, 1, int64(l.resolution))
	}
	return (r.Position() + 7) / 8
}

// untilZero returns the part of a text before the first byte that is zero.
//
// Parameters:
//   - text: the text.
func untilZero(text string) string {
	text, _, _ = strings.Cut(text, "\x00")
	return text
}
