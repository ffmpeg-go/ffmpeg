// The demuxer for ASF files
// Copyright (c) 2000, 2001 Fabrice Bellard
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

// Ported to Go from libavformat/asfdec_f.c in FFmpeg 9.1.

package asf

import (
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	maxPacketSize   = 1 << 29 // The sizes of the packets must be smaller than this.
	maxObjectSize   = 1 << 24 // The sizes of the media objects must be smaller than this.
	maxExtensions   = 8       // The number of the extensions that the demuxer uses for each stream.
	partHeaderSize  = 6       // A smaller number of bytes at the end of a packet cannot be a part of a media object.
	searchSize      = 32768   // The largest number of bytes to read to find the start of a packet.
	usualCorrection = 0x82    // The usual first byte of a packet. It tells that 2 bytes with error correction data follow.
	paletteSize     = 256 * 4
)

// These are the first bytes of the identifiers of the extensions that the demuxer uses.
const (
	extensionAspect = 0x54
	extensionTime   = 0x2A
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: descriptor.Name, LongName: descriptor.LongName, Options: []string{"export_xmp", "no_resync_search"}},
		Probe:      probe, NoBinarySearch: true, NoGenericSeek: true, Open: open,
	})
}

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if len(start) >= len(guidHeader) && string(start[:len(guidHeader)]) == guidHeader {
		return avformat.ProbeScoreMax
	}
	return 0
}

// payloadExtension describes additional data in the header of each part of a media object.
type payloadExtension struct {
	kind byte
	size uint16 // The value 0xFFFF tells that the size is in front of the data.
}

// scramble describes how audio data changes its position. Thus the loss of a packet causes many short errors, not a long one.
type scramble struct{ span, packetSize, chunkSize int }

// read reads the description. It does not keep a description that is not correct.
//
// Parameters:
//   - r: the reader.
func (s *scramble) read(r *avformat.Reader) {
	s.span, s.packetSize, s.chunkSize = int(r.Byte()), int(r.Uint16(little)), int(r.Uint16(little))
	r.Skip(2 + 1)
	if s.chunkSize == 0 || s.packetSize/s.chunkSize <= 1 || s.packetSize%s.chunkSize != 0 {
		s.span = 0
	}
}

// active tells if the data changes its position.
func (s *scramble) active() bool { return s.span > 1 }

// restore returns the data in its original sequence.
//
// Parameters:
//   - data: the data of a media object. Its size must be packetSize multiplied by span.
func (s *scramble) restore(data []byte) []byte {
	result := make([]byte, 0, len(data))
	for i := range len(data) / s.chunkSize {
		from := (i/s.span + i%s.span*(s.packetSize/s.chunkSize)) * s.chunkSize
		result = append(result, data[from:from+s.chunkSize]...)
	}
	return result
}

// media is the state of a stream.
type media struct {
	stream     int // The position of the stream in the input, or -1.
	extensions []payloadExtension
	scramble   scramble
	palette    []byte // The next packet must have these colors. It is nil if there are no new colors.
	skipToKey  bool   // Discard the data before the next key frame.

	packet     avcodec.Packet // The media object that is not complete.
	filled     int            // The number of bytes that the demuxer read.
	objectSize int
	clean      bool // The memory after the first missing part contains zeros.
}

// reset removes the data of a media object that is not complete.
func (m *media) reset() {
	m.packet.Release()
	m.filled, m.objectSize = 0, 0
}

// packetState is the state of the present packet and of its present part. The part belongs to one media object, or it contains
// several small media objects, which is a group.
type packetState struct {
	left       int // The number of bytes that the demuxer did not read.
	padding    int
	flags      byte
	properties byte
	sizeKind   byte
	parts      int // The number of parts that the demuxer did not read.

	media       *media
	key         bool
	offset      int // The position of the part in its media object.
	size        int
	objectTime  int64 // It can be avutil.NoTimestamp.
	replicated  int   // The number of bytes of the media object that each part repeats. The value 1 is the mark of a group.
	groupSize   int
	groupTime   int64 // The time of the next media object in a group. If it is zero, the demuxer must read the header of a part.
	groupPeriod int64
}

// demuxer reads ASF files.
type demuxer struct {
	in       *avformat.Input
	noSearch bool // Do not search for the start of a packet.

	dataObject     int64 // The position of the object with the packets after its identifier and its size.
	dataSize       int64 // The size of this object without its identifier and its size, or -1.
	preroll        int64 // The time to fill the buffer of a player, in milliseconds. All times in the packets contain it.
	packetSize     int64
	smallestPacket int64

	media            [streamCount]media
	packet           packetState
	position         int64 // The position of the present packet.
	correction       int   // 1: the packets start with the usual error correction data, -1: they do not, 0: not known.
	presentationTime bool  // The times are presentation times.
	index            int   // 1: the index is available, -1: the file has no index, 0: not known.
}

// field reads a number whose size is in two bits of a different field.
//
// Parameters:
//   - kind: the two lowest bits give the size.
//   - missing: the result if the size is zero.
//   - size: the function adds the number of bytes to this value.
func (d *demuxer) field(kind byte, missing uint32, size *int) uint32 {
	r := d.in.Reader
	switch kind & 3 {
	case 1:
		*size++
		return uint32(r.Byte())
	case 2:
		*size += 2
		return uint32(r.Uint16(little))
	case 3:
		*size += 4
		return r.Uint32(little)
	}
	return missing
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	for {
		found, err := d.readParts(p)
		if found || err != nil {
			return err
		}
		if err := d.startPacket(); err != nil && !d.in.Reader.EOF() {
			d.in.Warn(err.Error())
		}
		d.packet.groupTime = 0
	}
}

// startPacket reads the header of a packet.
func (d *demuxer) startPacket() error {
	r, s := d.in.Reader, &d.packet
	size, err := d.readCorrection()
	if err != nil {
		return err
	}
	length := int64(d.field(s.flags>>5, uint32(d.packetSize), &size))
	d.field(s.flags>>1, 0, &size) // The number of the packet.
	padding := int64(d.field(s.flags>>3, 0, &size))
	if length == 0 || length >= maxPacketSize {
		return fmt.Errorf("invalid packet length %d at %d", length, r.Tell())
	}
	if padding >= length {
		return fmt.Errorf("invalid padding size %d at %d", padding, r.Tell())
	}
	r.Next(4 + 2) // The time and the duration.
	s.parts, s.sizeKind = 1, 0x80
	if s.flags&1 != 0 {
		s.sizeKind = r.Byte()
		s.parts = int(s.sizeKind & 0x3F)
		size++
	}
	if s.left = int(length-padding) - size; s.left < 0 {
		s.left = 0
		return fmt.Errorf("invalid packet header length %d at %d", size, r.Tell())
	}
	s.padding = int(padding + max(d.smallestPacket-length, 0))
	return nil
}

// readCorrection reads the error correction data and the two bytes after it, which are the flags. The result is the number of
// bytes in the usual fields of the header until these flags, the time and the duration.
func (d *demuxer) readCorrection() (size int, err error) {
	r, s := d.in.Reader, &d.packet
	size = 8
	if d.correction > 0 {
		most := searchSize
		if d.noSearch {
			most = 3
		}
		var a, b, c byte
		for range most {
			if a, b, c = b, c, r.Byte(); a == usualCorrection && b == 0 && c == 0 {
				break
			}
		}
		if a != usualCorrection && !r.EOF() {
			d.in.Warn(fmt.Sprintf("bad packet header %x at %d", a, r.Tell()))
		}
		if a&0x8F == usualCorrection {
			if b != 0 || c != 0 {
				return 0, fmt.Errorf("the error correction data is not zero: %w", avutil.ErrInvalidData)
			}
			s.flags, s.properties = r.Byte(), r.Byte()
			return size + 3, nil
		}
		if !r.EOF() {
			r.Skip(-1)
		}
		s.flags, s.properties = a, b
		return size, nil
	}
	first := r.Byte()
	usual := false
	if first&0x80 != 0 {
		size++
		if first&0x60 == 0 {
			length := int(first & 0x0F)
			b, c := r.Byte(), r.Byte()
			r.Skip(int64(length) - 2)
			size += length
			usual = first == usualCorrection && b == 0 && c == 0
		}
		if first != usualCorrection {
			d.in.Warn("Invalid ECC byte")
		}
	}
	switch {
	case first&0x80 == 0:
		d.correction = -1
	case d.correction == 0 && usual:
		d.correction = 1
	case d.correction == 0:
		d.correction = -1
	}
	if s.flags = first; first&0x80 != 0 {
		s.flags = r.Byte()
	}
	s.properties = r.Byte()
	return size, nil
}

// readPartHeader reads the header of a part.
func (d *demuxer) readPartHeader() error {
	r, s := d.in.Reader, &d.packet
	size, first := 1, r.Byte()
	s.parts--
	s.key = first&0x80 != 0
	m := &d.media[first&0x7F]
	s.media = m
	d.field(s.properties>>4, 0, &size) // The number of the media object.
	offset := d.field(s.properties>>2, 0, &size)
	s.offset = int(offset)
	s.replicated = int(int32(d.field(s.properties, 0, &size)))
	if size+s.replicated > s.left {
		return fmt.Errorf("invalid size of the replicated data: %d", s.replicated)
	}
	switch {
	case s.replicated >= 8:
		if err := d.readReplicated(m); err != nil {
			return err
		}
		size += s.replicated
	case s.replicated == 1:
		s.groupTime, s.offset = int64(offset), 0
		s.groupPeriod = int64(r.Byte())
		size++
	case s.replicated != 0:
		return fmt.Errorf("unexpected size of the replicated data: %d", s.replicated)
	}
	if s.flags&1 == 0 {
		s.size = s.left - size
	} else {
		s.size = int(d.field(s.sizeKind>>6, 0, &size))
		if size > s.left {
			return fmt.Errorf("the header of a part is too large: %w", avutil.ErrInvalidData)
		}
		// Some programs count the end of the last part as padding.
		if missing := s.size - (s.left - size); missing > 0 {
			if missing > s.padding {
				return fmt.Errorf("invalid size of a part: %d", s.size)
			}
			s.left += missing
			s.padding -= missing
		}
	}
	if s.replicated == 1 {
		s.groupSize = s.size
	}
	s.left -= size
	return nil
}

// readReplicated reads the size and the time of a media object, and the extensions.
//
// Parameters:
//   - m: the stream.
func (d *demuxer) readReplicated(m *media) error {
	r, s := d.in.Reader, &d.packet
	end := r.Tell() + int64(s.replicated)
	size := r.Uint32(little)
	if size >= maxObjectSize {
		m.objectSize = 0
		return fmt.Errorf("invalid size of a media object: %d", size)
	}
	m.objectSize = int(size)
	s.objectTime = int64(r.Uint32(little))
	for _, e := range m.extensions {
		size := e.size
		if size == 0xFFFF {
			size = r.Uint16(little)
		}
		next := r.Tell() + int64(size)
		if next > end {
			d.in.Warn("too long payload")
			break
		}
		switch e.kind {
		case extensionAspect:
			aspect := avutil.Rational{Num: int(r.Byte()), Den: int(r.Byte())}
			if aspect.Num > 0 && aspect.Den > 0 && m.stream >= 0 {
				d.in.Streams[m.stream].Aspect = aspect
			}
		case extensionTime:
			r.Skip(8)
			s.objectTime = avutil.NoTimestamp
			if time := int64(r.Uint64(little)); time != -1 {
				s.objectTime = time / ticksPerMillisecond
			}
			d.presentationTime = true
		}
		r.SeekTo(next)
	}
	r.SeekTo(end)
	return nil
}

// readParts reads the parts of the present packet until a media object is complete.
//
// Parameters:
//   - p: the packet for the media object.
//
// The result is false if the demuxer must read the header of the next packet.
func (d *demuxer) readParts(p *avcodec.Packet) (found bool, err error) {
	r, s := d.in.Reader, &d.packet
	for {
		if r.EOF() {
			return false, io.EOF
		}
		if s.left < partHeaderSize || s.parts < 1 && s.groupTime == 0 {
			r.Skip(int64(max(s.left+s.padding, 0)))
			d.position = r.Tell()
			if d.dataSize != -1 && (d.position < d.dataObject || d.position-d.dataObject >= d.dataSize) {
				return false, io.EOF
			}
			return false, nil
		}
		if s.groupTime == 0 {
			if err := d.readPartHeader(); err != nil {
				d.in.Warn(err.Error())
				s.groupTime, s.parts = 0, 0
				continue
			}
			if !d.wanted(s.media) {
				s.groupTime = 0
				d.skipPart()
				continue
			}
			if s.offset == 0 {
				s.media.skipToKey = false
			}
		}
		m := s.media
		if m.filled == 0 && s.offset != 0 {
			d.skipPart() // The start of the media object is missing.
			continue
		}
		if s.replicated == 1 && !d.nextInGroup(m) {
			continue
		}
		if len(m.packet.Data) != m.objectSize || m.filled+s.size > len(m.packet.Data) {
			d.startObject(m)
		}
		if s.left -= s.size; s.left < 0 {
			continue
		}
		if s.offset >= len(m.packet.Data) || s.size > len(m.packet.Data)-s.offset {
			d.in.Warn(fmt.Sprintf("invalid position of a part: %d, %d not in %d", s.offset, s.size, len(m.packet.Data)))
			continue
		}
		if err := d.readPart(m); err != nil {
			return false, err
		}
		if m.filled == len(m.packet.Data) && d.finishObject(m) {
			*p, m.packet, m.filled = m.packet, avcodec.Packet{}, 0
			return true, nil
		}
	}
}

// wanted tells if the demuxer must read the present part.
//
// Parameters:
//   - m: the stream of the part.
func (d *demuxer) wanted(m *media) bool {
	if m.stream < 0 {
		d.in.Warn("skipping a part of an unknown stream")
		return false
	}
	discard := d.in.Streams[m.stream].Discard
	return discard < avcodec.DiscardAll && (d.packet.key || discard < avcodec.DiscardNonKey && !m.skipToKey)
}

// skipPart goes to the end of the present part.
func (d *demuxer) skipPart() {
	d.in.Reader.Skip(int64(d.packet.size))
	d.packet.left -= d.packet.size
}

// nextInGroup reads the header of the next media object in a group.
//
// Parameters:
//   - m: the stream.
//
// The result is false if there are no more media objects.
func (d *demuxer) nextInGroup(m *media) bool {
	r, s := d.in.Reader, &d.packet
	s.objectTime = s.groupTime
	s.groupTime += s.groupPeriod
	s.size = int(r.Byte())
	m.objectSize = s.size
	s.left--
	s.groupSize--
	if s.groupSize < m.objectSize {
		s.groupTime = 0
		r.Skip(int64(s.groupSize))
		s.left -= s.groupSize
		return false
	}
	s.groupSize -= m.objectSize
	return true
}

// startObject starts a new media object. It discards the present media object of the stream if this is not complete.
//
// Parameters:
//   - m: the stream.
func (d *demuxer) startObject(m *media) {
	s := &d.packet
	if m.packet.Data != nil {
		m.filled = 0
		m.packet.Release()
	}
	p := &m.packet
	p.Allocate(m.objectSize)
	p.PTS, p.DTS = avutil.NoTimestamp, avutil.NoTimestamp
	if s.objectTime != avutil.NoTimestamp {
		if time := s.objectTime - d.preroll; d.presentationTime {
			p.PTS = time
		} else {
			p.DTS = time
		}
	}
	p.Stream, p.Position = m.stream, d.position
	p.Key = s.key || d.in.Streams[m.stream].Type == avcodec.Audio
	m.clean = false
	if m.palette != nil {
		p.SideData.Set(avcodec.SidePalette, m.palette)
		m.palette = nil
	}
}

// readPart reads the data of the present part.
//
// Parameters:
//   - m: the stream.
func (d *demuxer) readPart(m *media) error {
	s := &d.packet
	if s.offset != m.filled && !m.clean {
		clear(m.packet.Data[m.filled:])
		m.clean = true
	}
	part := m.packet.Data[s.offset:][:s.size]
	if n := d.in.Reader.Read(part); n < len(part) {
		if n == 0 {
			if err := d.in.Reader.Err(); err != nil {
				return err
			}
			return io.EOF
		}
		if m.scramble.active() {
			clear(part[n:])
		} else {
			part = part[:n]
			m.packet.Data = m.packet.Data[:s.offset+n]
		}
	}
	if key := d.in.Key(); len(key) == keySize {
		decrypt(key, part)
	}
	m.filled += len(part)
	return nil
}

// finishObject completes the data of a media object.
//
// Parameters:
//   - m: the stream.
//
// The result is false if the media object is empty. Then the function discards it.
func (d *demuxer) finishObject(m *media) bool {
	data := m.packet.Data
	if d.in.Streams[m.stream].ID == avcodec.MPEG2Video && len(data) > 100 && isZero(data) {
		m.filled = 0 // The files of some television recorders have these media objects.
		m.packet.Release()
		return false
	}
	if m.scramble.active() {
		if want := m.scramble.packetSize * m.scramble.span; len(data) != want {
			d.in.Warn(fmt.Sprintf("a media object has %d bytes, but the header gives %d", len(data), want))
		} else {
			m.packet.SetBuffer(nil, m.scramble.restore(data))
		}
	}
	return true
}

// isZero tells if all bytes are zero.
//
// Parameters:
//   - data: the bytes.
func isZero(data []byte) bool {
	for _, b := range data {
		if b != 0 {
			return false
		}
	}
	return true
}

// reset removes all data that belongs to the position in the file.
func (d *demuxer) reset() {
	d.packet = packetState{}
	for i := range d.media {
		d.media[i].reset()
	}
}

// Close releases the memory of the media objects that are not complete.
func (d *demuxer) Close() error {
	d.reset()
	return nil
}

// finishSeek prepares the demuxer for a new position. Each video stream starts at its next key frame.
func (d *demuxer) finishSeek() {
	d.reset()
	for i := range d.media {
		if m := &d.media[i]; m.stream >= 0 && d.in.Streams[m.stream].Type == avcodec.Video {
			m.skipToKey = true
		}
	}
}

// firstPacket returns the position of the first packet.
func (d *demuxer) firstPacket() int64 { return d.dataObject + 16 + 8 + 2 }

// ReadTime implements [avformat.TimeReader].
func (d *demuxer) ReadTime(s *avformat.Stream, position, _ int64) (at, time int64) {
	last := make([]int64, len(d.in.Streams)) // The positions after the last key frames.
	for i := range last {
		last[i] = position
	}
	if d.packetSize > 0 {
		position = (position+d.packetSize-1-d.firstPacket())/d.packetSize*d.packetSize + d.firstPacket()
	}
	if d.in.Reader.SeekTo(position) != nil {
		return position, avutil.NoTimestamp
	}
	d.in.Flush()
	d.reset()
	for {
		var p avcodec.Packet
		if d.in.ReadPacket(&p) != nil {
			return position, avutil.NoTimestamp
		}
		stream, at, time, size, key := p.Stream, p.Position, p.DTS, len(p.Data), p.Key
		p.Release()
		if !key {
			continue
		}
		d.in.Streams[stream].AddEntry(avformat.IndexEntry{
			Position: at, Time: time, Size: size, Distance: int(at - last[stream] + 1), Key: true,
		})
		last[stream] = at + 1
		if stream == s.Index {
			return at, time
		}
	}
}

// readIndex reads the index after the packets.
//
// Parameters:
//   - s: the stream that gets the entries.
//
// The result is a value for the field index.
func (d *demuxer) readIndex(s *avformat.Stream) int {
	r := d.in.Reader
	defer r.SeekTo(r.Tell())
	if r.SeekTo(d.dataObject+d.dataSize) != nil {
		return -1
	}
	// Other objects can come before the index.
	for {
		id := r.Next(16)
		if len(id) < 16 {
			return -1
		}
		size := int64(r.Uint64(little))
		if string(id) == guidIndex {
			break
		}
		if size < objectHeaderSize || r.EOF() {
			return 0
		}
		r.Skip(size - objectHeaderSize)
	}
	r.Skip(16)
	interval := int64(r.Uint64(little))
	r.Skip(4) // The largest number of packets of an entry.
	count, last := int32(r.Uint32(little)), int64(-1)
	for i := range int64(count) {
		position := d.firstPacket() + d.packetSize*int64(int32(r.Uint32(little)))
		r.Uint16(little) // The number of packets.
		if r.EOF() {
			return -1
		}
		if position == last {
			continue
		}
		time := avutil.Rescale(interval, i, ticksPerMillisecond, avutil.RoundNearest) - d.preroll
		s.AddEntry(avformat.IndexEntry{Position: position, Time: max(time, 0), Size: int(d.packetSize), Key: true})
		last = position
	}
	if count > 1 {
		return 1
	}
	return 0
}

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	if d.packetSize <= 0 {
		return fmt.Errorf("the packets have no size: %w", avutil.ErrUnsupported)
	}
	if time == 0 {
		d.reset()
		d.in.Reader.SeekTo(d.firstPacket())
		return nil
	}
	if d.index == 0 {
		d.index = d.readIndex(s)
	}
	if d.index > 0 {
		if i := s.Entries.Search(time, flags); i >= 0 {
			if err := d.in.Reader.SeekTo(s.Entries[i].Position); err != nil {
				return err
			}
			d.finishSeek()
			return nil
		}
	}
	if err := d.in.SeekBinary(d, s, time, flags); err != nil {
		return err
	}
	d.finishSeek()
	return nil
}
