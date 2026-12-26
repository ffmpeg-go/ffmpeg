// Demuxer for GXF files
// Copyright (c) 2006 Reimar Doeffinger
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

// Ported to Go from libavformat/gxf.c in FFmpeg 9.1.

// Package gxf reads and writes GXF files (General eXchange Format, SMPTE 360M). Video servers of television studios use them.
//
// A file is a list of packets. A MAP packet describes the tracks. An FLT packet is an index, and a UMF packet has more information about
// the material. The unit of time is one field.
package gxf

import (
	"encoding/binary"
	"fmt"
	"io"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	d := avformat.Descriptor{Name: "gxf", LongName: "GXF (General eXchange Format)"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, Probe: probe, Open: open})
	d.Extensions = []string{"gxf"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{Descriptor: d, AudioCodec: avcodec.PCMS16LE, VideoCodec: avcodec.MPEG2Video, New: newMuxer})
}

// These are the types of the packets.
const (
	mapPacket   = 0xBC
	mediaPacket = 0xBF
	endPacket   = 0xFB
	indexPacket = 0xFC
	umfPacket   = 0xFD
)

const (
	headerSize = 16
	leader     = "\x00\x00\x00\x00\x01"     // The first bytes of a packet.
	trailer    = "\x00\x00\x00\x00\xe1\xe2" // The last bytes of the header of a packet.
	indexMost  = 1000                       // The largest number of entries in an index.
	indexUnit  = 1024                       // The unit of the positions in an index.
	soundRate  = 48000
)

// These are the tags in a MAP packet.
const (
	materialName = 0x40
	firstField   = 0x41
	lastField    = 0x42
	markIn       = 0x43
	markOut      = 0x44
	materialSize = 0x45
	trackName    = 0x4C
	trackExtra   = 0x4D
	trackVersion = 0x4E
	trackMPEG    = 0x4F
	trackRate    = 0x50
	trackLines   = 0x51
	trackFields  = 0x52
)

// These are the types of the tracks that are important for the program.
const (
	timecodeNTSC = 7
	timecodePAL  = 8
	timecodeHD   = 24
)

// rates contains the frame rates. The first one has the number 1.
var rates = [...]avutil.Rational{{Num: 60, Den: 1}, {Num: 60000, Den: 1001}, {Num: 50, Den: 1}, {Num: 30, Den: 1}, {Num: 30000, Den: 1001},
	{Num: 25, Den: 1}, {Num: 24, Den: 1}, {Num: 24000, Den: 1001}}

// umfRates contains the frame rates for the bits in a UMF packet.
var umfRates = [...]avutil.Rational{{Num: 50, Den: 1}, {Num: 60000, Den: 1001}, {Num: 24, Den: 1}, {Num: 25, Den: 1}, {Num: 30000, Den: 1001}}

// demuxer reads GXF files.
type demuxer struct {
	*avformat.Reader
	in             *avformat.Input
	first, last    int64           // The first and the last field, or avutil.NoTimestamp.
	rate           avutil.Rational // The frame rate of the track that the program read last.
	fieldsPerFrame int             // The number of fields of a frame in this track, or 0.
	extra          uint64          // The additional data of this track.
}

func probe(start []byte) int {
	if len(start) >= headerSize && string(start[:6]) == leader+string([]byte{mapPacket}) && string(start[10:headerSize]) == trailer {
		return avformat.ProbeScoreMax
	}
	return 0
}

// open reads the packets before the media packets. As in FFmpeg, an error in the MAP packet gives a file without streams.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{Reader: in.Reader, in: in}
	base, ok := d.readMap()
	if !ok {
		return d, nil
	}
	kind, size, err := d.readHeader()
	if err == nil && kind == indexPacket {
		d.readIndex(size)
		kind, size, err = d.readHeader()
	}
	if err != nil {
		return nil, err
	}
	if kind == umfPacket {
		size, base = d.readUMF(size, base)
	}
	d.Skip(int64(size))
	if base.Num == 0 || base.Den == 0 {
		base = avutil.Rational{Num: 1001, Den: 60000} // Files with only audio have this rate.
	}
	for _, s := range in.Streams {
		s.SetTimeBase(32, int64(base.Num), int64(base.Den))
	}
	return d, nil
}

// readHeader reads the header of a packet. The result is the type and the number of bytes that follow.
func (d *demuxer) readHeader() (kind byte, size int, err error) {
	var h [headerSize]byte
	n := d.Read(h[:])
	size = int(binary.BigEndian.Uint32(h[6:]))
	if n < headerSize || string(h[:len(leader)]) != leader || size>>24 != 0 || size < headerSize || string(h[10:]) != trailer {
		return 0, 0, fmt.Errorf("the header of a packet is not correct: %w", avutil.ErrInvalidData)
	}
	return h[5], size - headerSize, nil
}

// readMap reads the MAP packet and adds the streams. The first result is the unit of time, or zero if it is not known. The second result is
// false if the packet is not correct.
func (d *demuxer) readMap() (base avutil.Rational, ok bool) {
	const version, isListed, trackMask = 0xE0, 0xC0, 0x3F
	kind, size, err := d.readHeader()
	if err != nil || kind != mapPacket {
		d.in.Warn("the file has no MAP packet")
		return base, false
	}
	if d.Byte() != version || d.Byte() != 0xFF {
		d.in.Warn("the version of the MAP packet is not known")
		return base, false
	}
	length := int(d.Big16())
	if size -= 4; length > size {
		d.in.Warn("the description of the material is too long")
		return base, false
	}
	size -= length
	d.first, d.last = avutil.NoTimestamp, avutil.NoTimestamp
	d.readTags(length, func(tag byte, size int, data []byte) {
		if size == 4 && tag == firstField {
			d.first = int64(binary.BigEndian.Uint32(data))
		} else if size == 4 && tag == lastField {
			d.last = int64(binary.BigEndian.Uint32(data))
		}
	})
	length = int(d.Big16())
	if size -= 2; length > size {
		d.in.Warn("the description of the tracks is too long")
		return base, false
	}
	size -= length
	for length > 0 {
		kind, id := d.Byte(), d.Byte()
		trackSize := int(d.Big16())
		length -= 4 + trackSize
		if kind&0x80 == 0 || id&isListed != isListed {
			d.in.Warn("the type or the number of a track is not correct")
			continue
		}
		kind &= 0x7F
		d.readTrack(trackSize)
		if kind == timecodeNTSC || kind == timecodePAL || kind == timecodeHD {
			d.setTimecode("timecode", uint32(d.extra))
		}
		s := d.stream(int(id&trackMask), int(kind))
		if base.Num == 0 || base.Den == 0 {
			base = avutil.Rational{Num: d.rate.Den, Den: d.rate.Num * 2}
		}
		if s.Start = d.first; d.first != avutil.NoTimestamp && d.last != avutil.NoTimestamp {
			s.Duration = d.last - d.first
		}
	}
	if length < 0 {
		d.in.Warn("the length of the description of the tracks is not correct")
	}
	d.Skip(int64(size))
	return base, true
}

// readTags reads a list of tags. It goes to the end of the list.
//
// Parameters:
//   - length: the number of bytes in the list.
//   - use: receives each tag, its size, and its data if there are not more than 8 bytes.
func (d *demuxer) readTags(length int, use func(tag byte, size int, data []byte)) {
	for length >= 2 {
		tag, size := d.Byte(), int(d.Byte())
		if length -= 2; size > length {
			break
		}
		length -= size
		var data [8]byte
		if size == 4 || size == len(data) {
			d.Read(data[:size])
		} else {
			d.Skip(int64(size))
		}
		use(tag, size, data[:])
	}
	d.Skip(int64(length))
}

// readTrack reads the description of a track.
//
// Parameters:
//   - length: the number of bytes.
func (d *demuxer) readTrack(length int) {
	d.rate, d.fieldsPerFrame, d.extra = avutil.Rational{}, 0, 0x80000000
	d.readTags(length, func(tag byte, size int, data []byte) {
		value := binary.BigEndian.Uint32(data)
		switch {
		case size == 4 && tag == trackRate:
			if d.rate = (avutil.Rational{}); value >= 1 && value <= uint32(len(rates)) {
				d.rate = rates[value-1]
			}
		case size == 4 && tag == trackFields && (value == 1 || value == 2):
			d.fieldsPerFrame = int(value)
		case size == 8 && tag == trackExtra:
			d.extra = binary.LittleEndian.Uint64(data)
		}
	})
}

// readUMF reads the UMF packet. The results are the number of bytes that remain, and the unit of time.
//
// Parameters:
//   - size: the number of bytes in the packet.
//   - base: the unit of time from the MAP packet, or zero.
func (d *demuxer) readUMF(size int, base avutil.Rational) (int, avutil.Rational) {
	const start, marks, rateBits = 0x39, 0x18, 0x1F
	if size < start {
		return size, base
	}
	size -= start
	d.Skip(5 + 0x30) // The preamble and the description of the parts.
	if rate := umfRates[max(bits.Len32(d.Uint32(binary.LittleEndian)>>6&rateBits)-1, 0)]; base.Num == 0 || base.Den == 0 {
		d.in.Warn("the tracks have no frame rate, thus the program uses the rate of the material, which can be incorrect")
		base = avutil.Rational{Num: rate.Den, Den: rate.Num * 2}
	}
	if size >= marks {
		size -= marks
		d.Skip(16)
		d.setTimecode("timecode_at_mark_in", d.Uint32(binary.LittleEndian))
		d.setTimecode("timecode_at_mark_out", d.Uint32(binary.LittleEndian))
	}
	return size, base
}

// setTimecode adds a timecode to the metadata.
//
// Parameters:
//   - key: the name of the metadata.
//   - code: the timecode. It is not valid if its highest bit is set.
func (d *demuxer) setTimecode(key string, code uint32) {
	if code>>31 != 0 {
		return
	}
	frame, separator := int(code&0xFF), ':'
	if d.fieldsPerFrame != 0 {
		frame /= d.fieldsPerFrame
	}
	if code>>29&1 != 0 {
		separator = ';' // The numbers of some frames are not used.
	}
	d.in.Metadata.Set(key, fmt.Sprintf("%02d:%02d:%02d%c%02d", code>>24&0x1F, code>>16&0xFF, code>>8&0xFF, separator, frame))
}

// readIndex reads an index. The entries belong to the first stream, and they are for all streams.
//
// Parameters:
//   - size: the number of bytes in the packet.
func (d *demuxer) readIndex(size int) {
	if size < 8 {
		return
	}
	fields, count := int64(d.Uint32(binary.LittleEndian)), int64(d.Uint32(binary.LittleEndian))
	size -= 8
	if d.in.Flags&avformat.FlagIgnoreIndex == 0 && len(d.in.Streams) > 0 {
		if count > indexMost {
			d.in.Warn(fmt.Sprintf("the index has too many entries: %d", count))
			count = indexMost
		}
		if int64(size) >= 4*count {
			size -= 4 * int(count)
			s := d.in.Streams[0]
			s.AddEntry(avformat.IndexEntry{})
			for i := range count {
				s.AddEntry(avformat.IndexEntry{Position: int64(d.Uint32(binary.LittleEndian)) * indexUnit, Time: i*fields + 1})
			}
		} else {
			d.in.Warn("the length of the index is not correct")
		}
	}
	d.Skip(int64(size))
}

// trackCodec gives the codec for some types of tracks.
type trackCodec struct {
	id    avcodec.ID
	kinds []int
}

// videoCodecs contains the types of the video tracks.
var videoCodecs = []trackCodec{
	{avcodec.MJPEG, []int{3, 4}}, {"dvvideo", []int{13, 14, 15, 16, 25}}, {avcodec.MPEG2Video, []int{11, 12, 20}},
	{avcodec.MPEG1Video, []int{22, 23}}, {avcodec.H264, []int{26, 29}}, {"dnxhd", []int{30}},
}

// stream returns the stream of a track. It adds the stream if it is new.
//
// Parameters:
//   - id: the number of the track.
//   - kind: the type of the track.
func (d *demuxer) stream(id, kind int) *avformat.Stream {
	for _, s := range d.in.Streams {
		if s.Code == id {
			return s
		}
	}
	const pcm24, pcm16, ac3 = 9, 10, 17
	format := avcodec.Parameters{ID: avcodec.None}
	switch kind {
	case pcm24:
		format = pcmFormat("pcm_s24le", 24)
	case pcm16:
		format = pcmFormat(avcodec.PCMS16LE, 16)
	case ac3:
		format = avcodec.Parameters{Type: avcodec.Audio, ID: "ac3", SampleRate: soundRate, Layout: avutil.DefaultLayout(2)}
	case timecodeNTSC, timecodePAL, timecodeHD:
		format.Type = avcodec.Data
	}
	for _, codec := range videoCodecs {
		for _, k := range codec.kinds {
			if k == kind {
				format.Type, format.ID = avcodec.Video, codec.id
			}
		}
	}
	s := d.in.AddStream(format, avutil.Rational{Num: 1, Den: 90000})
	s.Code = id
	switch format.ID {
	case avcodec.MPEG1Video, avcodec.MPEG2Video, avcodec.H264:
		s.Parsing = avformat.ParseHeaders // The parser finds the key frames.
	}
	return s
}

// pcmFormat returns the parameters of a track with uncompressed audio.
//
// Parameters:
//   - id: the codec.
//   - size: the number of bits of a sample.
func pcmFormat(id avcodec.ID, size int) avcodec.Parameters {
	return avcodec.Parameters{
		Type: avcodec.Audio, ID: id, SampleRate: soundRate, Layout: avutil.DefaultLayout(1), BitsPerCodedSample: size,
		BitRate: int64(size * soundRate), BlockAlign: size / 8,
	}
}

// ReadPacket implements [avformat.Demuxer].
//
// Parameters:
//   - p: receives the packet.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	const mediaHeader = 16
	for !d.EOF() {
		kind, size, err := d.readHeader()
		if err != nil {
			return err
		}
		if kind == indexPacket {
			d.readIndex(size)
			continue
		}
		if kind != mediaPacket {
			d.Skip(int64(size))
			continue
		}
		if size < mediaHeader {
			d.in.Warn("the length of a media packet is not correct")
			continue
		}
		size -= mediaHeader
		track, id := d.Byte(), d.Byte()
		s := d.stream(int(id), int(track))
		field, info := d.Big32(), d.Big32()
		d.Skip(6)
		rest := 0
		if s.ID == avcodec.PCMS16LE || s.ID == "pcm_s24le" {
			// The packet always has the same size, but the program needs only a part of its samples.
			first, last, width := int(int32(info)>>16), int(info&0xFFFF), s.ID.BitsPerSample()/8
			if first <= last && last*width <= size {
				d.Skip(int64(first * width))
				rest, size = size-last*width, (last-first)*width
			} else {
				d.in.Warn("the numbers of the first and the last sample are not correct")
			}
		}
		err = d.Reader.ReadPacket(p, size)
		d.Skip(int64(rest))
		p.Stream, p.DTS = s.Index, int64(int32(field))
		if s.ID == "dvvideo" {
			p.Duration = int64(d.fieldsPerFrame)
		}
		return err
	}
	return io.EOF
}

// synchronize finds a media packet. The result is the time of the last packet that the function found, or avutil.NoTimestamp.
//
// Parameters:
//   - most: the largest number of bytes that the function examines.
//   - time: the function continues if the time of a packet is lower. It is negative if the time is not important.
func (d *demuxer) synchronize(most uint64, time int32) int64 {
	found, at := int64(avutil.NoTimestamp), int64(0)
	state, read := d.Big32(), uint64(0)
	next := func() bool {
		if read == most || d.EOF() {
			return false
		}
		read++
		state = state<<8 | uint32(d.Byte())
		return true
	}
	for {
		// The leader is four zero bytes and the number 1.
		for state != 0 && next() {
		}
		if state != 0 || !next() {
			break
		}
		if state != 1 {
			continue
		}
		after := d.Tell()
		d.Skip(-int64(len(leader)))
		if kind, _, err := d.readHeader(); err != nil || kind != mediaPacket {
			d.SeekTo(after)
			continue
		}
		d.Skip(2)
		found = int64(d.Big32())
		at = d.Tell() - headerSize - 6
		if time < 0 || int64(time) <= found || d.SeekTo(after) != nil {
			break
		}
	}
	if at != 0 {
		d.SeekTo(at)
	}
	return found
}

// Seek implements [avformat.Seeker]. If the index is not sufficient, the program finds the time without it.
//
// Parameters:
//   - s: the stream.
//   - time: the time.
func (d *demuxer) Seek(s *avformat.Stream, time int64, _ avformat.SeekFlags) error {
	const least, most, tolerance = 200 << 10, 100 << 20, 4
	time = max(time, s.Start)
	entries := d.in.Streams[0].Entries
	i := entries.Search(time-s.Start, avformat.SeekAny|avformat.SeekBackward)
	if i < 0 {
		return fmt.Errorf("the index does not contain the time %d", time)
	}
	position, limit := entries[i].Position, int64(most)
	if i < len(entries)-2 {
		limit = entries[i+2].Position - position
	}
	if err := d.SeekTo(position); err != nil {
		return err
	}
	if found := d.synchronize(uint64(max(limit, least)), int32(time)); max(found-time, time-found) > tolerance {
		return fmt.Errorf("there is no packet for the time %d", time)
	}
	return nil
}

// ReadTime implements [avformat.TimeReader]. The time is the same for all streams.
//
// Parameters:
//   - position, limit: the range that the function examines.
func (d *demuxer) ReadTime(_ *avformat.Stream, position, limit int64) (at, time int64) {
	if d.SeekTo(position) != nil {
		return position, avutil.NoTimestamp
	}
	time = d.synchronize(uint64(limit-position), -1)
	return d.Tell(), time
}
