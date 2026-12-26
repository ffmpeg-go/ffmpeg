// Demuxer for the recordings of Windows Media Center
// Copyright (c) 2010-2011 Peter Ross <pross@xvid.org>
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

// Ported to Go from libavformat/wtvdec.c and libavformat/wtv_common.c in FFmpeg 9.1.

// Package wtv reads and writes WTV files, the recordings of television programs from Windows Media Center.
//
// A WTV file is a small file system. Its root directory contains the names of files, and lists of the sectors in which they are. The file
// "timeline" has the packets, and other files have the metadata and the index.
package wtv

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/asf"
	"github.com/avsuite-go/ffmpeg/avformat/mpegts"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	d := avformat.Descriptor{Name: "wtv", LongName: "Windows Television (WTV)"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, Probe: probe, ShowCodes: true, Open: open})
	d.Extensions = []string{"wtv"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, AudioCodec: avcodec.AC3, VideoCodec: avcodec.MPEG2Video, Tags: avformat.TagTables{riff.VideoTags, riff.AudioTags}, New: newMuxer,
	})
}

// These are the identifiers of the file and its directory.
const (
	guidFile      = "\xB7\xD8\x00\x20\x37\x49\xDA\x11\xA6\x4E\x00\x07\xE9\x5E\xAD\x8D"
	guidDirectory = "\x92\xB7\x74\x91\x59\x70\x70\x44\x88\xDF\x06\x3B\x82\xCC\x21\x3D"
	guidMetadata  = "\x5A\xFE\xD7\x6D\xC8\x1D\x8F\x4A\x99\x22\xFA\xB1\x1C\x38\x14\x53"
)

// These are the identifiers of the chunks in the timeline.
const (
	guidTimestamp   = "\x5B\x05\xE6\x1B\x97\xA9\x49\x43\x88\x17\x1A\x65\x5A\x29\x8A\x97"
	guidData        = "\x95\xC3\xD2\xC2\x7E\x9A\xDA\x11\x8B\xF7\x00\x07\xE9\x5E\xAD\x8D"
	guidStream1     = "\xA1\xC3\xD2\xC2\x7E\x9A\xDA\x11\x8B\xF7\x00\x07\xE9\x5E\xAD\x8D"
	guidStream2     = "\xA2\xC3\xD2\xC2\x7E\x9A\xDA\x11\x8B\xF7\x00\x07\xE9\x5E\xAD\x8D"
	guidDescription = "\xED\xA4\x13\x23\x2D\xBF\x4F\x45\xAD\x8A\xD9\x5B\xA7\xF9\x1F\xEE"
	guidSync        = "\x97\xC3\xD2\xC2\x7E\x9A\xDA\x11\x8B\xF7\x00\x07\xE9\x5E\xAD\x8D"
	guidIndex       = "\x96\xC3\xD2\xC2\x7E\x9A\xDA\x11\x8B\xF7\x00\x07\xE9\x5E\xAD\x8D"

	guidSubtitle         = "\x48\xC0\xCE\x5D\xB9\xD0\x63\x41\x87\x2C\x4F\x32\x22\x3B\xE8\x8A"
	guidLanguage         = "\x6D\x66\x92\xE2\x02\x9C\x8D\x44\xAA\x8D\x78\x1A\x93\xFD\xC3\x95"
	guidAudioDescriptor  = "\x1C\xD4\x7B\x10\xDA\xA6\x91\x46\x83\x69\x11\xB2\xCD\xAA\x28\x8E"
	guidCtxADescriptor   = "\xE6\xA2\xB4\x3A\x47\x42\x34\x4B\x89\x6C\x30\xAF\xA5\xD2\x1C\x24"
	guidCSDescriptor     = "\xD9\x79\xE7\xEf\xF0\x97\x86\x47\x80\x0D\x95\xCF\x50\x5D\xDC\x66"
	guidScrambling       = "\xC4\xE1\xD4\x4B\xA1\x90\x09\x41\x82\x36\x27\xF0\x0E\x7D\xCC\x5B"
	guidStreamIdentifier = "\x68\xAB\xF1\xCA\x53\xE1\x41\x4D\xA6\xB3\xA7\xC9\x98\xDB\x75\xEE"
	guidTeletext         = "\x50\xD9\x99\x95\x33\x5F\x17\x46\xAF\x7C\x1E\x54\xB5\x10\xDA\xA3"
	guidAudioType        = "\xBE\xBF\x1C\x50\x49\xB8\xCE\x42\x9B\xE9\x3D\xB8\x69\xFB\x82\xB3"
	guidProtection       = "\x83\x95\x74\x40\x9D\x6B\xEC\x4E\xB4\x3C\x67\xA1\x80\x1E\x1A\x9B"
)

// These are the identifiers of the types of streams, the codecs and the headers of the codecs.
const (
	typeAudio    = "auds\x00\x00\x10\x00\x80\x00\x00\xAA\x00\x38\x9B\x71"
	typeVideo    = "vids\x00\x00\x10\x00\x80\x00\x00\xAA\x00\x38\x9B\x71"
	typePES      = "\x20\x80\x6D\xE0\x46\xDB\xCF\x11\xB4\xD1\x00\x80\x5F\x6C\xBB\xEA"
	typeCaptions = "\x89\x8A\x8B\xB8\x49\xB0\x80\x4C\xAD\xCF\x58\x98\x98\x5E\x22\xC1"
	typeSections = "\x6C\x17\x5F\x45\x06\x4B\xCE\x47\x9A\xEF\x8C\xAE\xF7\x3D\xF7\xB5"

	codecProcessed = "\x28\xBD\xAD\x46\xD0\x6F\x96\x47\x93\xB2\x15\x5C\x51\xDC\x04\x8D" // The real identifiers are at the end of the header.
	codecMPEG1     = "\x81\xEB\x36\xE4\x4F\x52\xCE\x11\x9F\x53\x00\x20\xAF\x0B\xA7\x70"
	codecMPEG2     = "\x26\x80\x6D\xE0\x46\xDB\xCF\x11\xB4\xD1\x00\x80\x5F\x6C\xBB\xEA"
	codecSubtitle  = "\xC3\xCB\xFF\x34\xB3\xD5\x71\x41\x90\x02\xD4\xC6\x03\x01\x69\x7F"
	codecTeletext  = "\xE3\x76\x2A\xF7\x0A\xEB\xD0\x11\xAC\xE4\x00\x00\xC0\xCC\x16\xBA"
	codecCaptions  = "\xAA\xDD\x2A\xF5\xF0\x36\xF5\x43\x95\xEA\x6D\x86\x64\x84\x26\x2A"
	codecSections  = "\x79\x85\x9F\x4A\xF8\x6B\x92\x43\x8A\x6D\xD2\xDD\x09\xFA\x78\x61"

	formatProcessed = "\x6F\xB3\x39\x67\x5F\x1D\xC2\x4A\x81\x92\x28\xBB\x0E\x73\xD1\x6A"
	formatNone      = "\xD6\x17\x64\x0F\x18\xC3\xD0\x11\xA4\x3F\x00\xA0\xC9\x22\x31\x96"
	formatWave      = "\x81\x9F\x58\x05\x56\xC3\xCE\x11\xBF\x01\x00\xAA\x00\x55\x59\x5A"
	formatMPEG2     = "\xE3\x80\x6D\xE0\x46\xDB\xCF\x11\xB4\xD1\x00\x80\x5F\x6C\xBB\xEA"
	formatVideo     = "\xA0\x76\x2A\xF7\x0A\xEB\xD0\x11\xAC\xE4\x00\x00\xC0\xCC\x16\xBA"
)

// These are the names of the files in the root directory.
const (
	nameTimeline = "timeline"
	nameEvents   = "timeline.table.0.entries.Events"
	nameMetadata = "table.0.entries.legacy_attrib"
	nameTimes    = "table.0.entries.time"
)

// These are the types of the values in the metadata.
const (
	valueInt32 = iota
	valueText
	valueBytes
	valueBool
	valueInt64
	valueInt16
	valueIdentifier
)

const (
	sectorBits    = 12
	sectorSize    = 1 << sectorBits
	bigSectorBits = 18 // The number of bits for the position in a large sector.

	directoryHeader = 40 // The number of bytes in an entry of the directory before the name.
	rootPosition    = 0x30
	chunkHeader     = 32
	timeScale       = 10_000_000
	identifierSize  = 16

	hasSmallSectors = 1 << 63 // A flag in the length of a file.
	lengthMask      = 1<<48 - 1
)

var little = binary.LittleEndian

// padded returns the size with the padding of a chunk or a name.
//
// Parameters:
//   - size: the size.
func padded[T int | int64](size T) T { return (size + 7) &^ 7 }

// probe examines the start of a file.
//
// Parameters:
//   - data: the first bytes.
func probe(data []byte) int {
	if len(data) >= identifierSize && string(data[:identifierSize]) == guidFile {
		return avformat.ProbeScoreMax
	}
	return 0
}

// demuxer reads WTV files.
type demuxer struct {
	*avformat.Reader // It reads the file "timeline".
	in               *avformat.Input
	seen             map[*avformat.Stream]bool // The streams that have packets.
	index            avformat.Index            // Its positions are in the timeline, and its times start at zero.
	epoch            int64                     // The first time.
	time             int64                     // The time of the next data chunk.
	lastTime         int64                     // The last correct time.
}

// open reads the directory, the metadata and the index.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	r.Skip(rootPosition)
	size := r.Uint32(little)
	if size > sectorSize {
		return nil, fmt.Errorf("the root directory is larger than a sector: %w", avutil.ErrInvalidData)
	}
	r.Skip(4)
	if err := r.SeekTo(int64(r.Uint32(little)) << sectorBits); err != nil {
		return nil, err
	}
	root := directory{in: in, data: make([]byte, size)}
	root.data = root.data[:r.Read(root.data)]

	d := &demuxer{
		in: in, Reader: root.open(nameTimeline), seen: map[*avformat.Stream]bool{}, epoch: avutil.NoTimestamp, time: avutil.NoTimestamp,
		lastTime: avutil.NoTimestamp,
	}
	if d.Reader == nil {
		return nil, fmt.Errorf("the file has no packets: %w", avutil.ErrInvalidData)
	}
	if _, _, err := d.findData(); err != nil {
		return nil, err
	}
	d.Skip(-chunkHeader)
	if file := root.open(nameMetadata); file != nil {
		(&metadataReader{file, in}).read()
	}
	in.NoHeader = true // A recording can start with chunks that do not describe all streams.
	if len(in.Streams) > 0 {
		d.readIndex(&root, in.Streams[0])
	}
	return d, nil
}

// readIndex reads the index. The first file gives the time of some chunks, and the second file gives the positions of other chunks.
//
// Parameters:
//   - root: the root directory.
//   - s: the function sets the duration of this stream.
func (d *demuxer) readIndex(root *directory, s *avformat.Stream) {
	times := root.open(nameTimes)
	if times == nil {
		return
	}
	for {
		time, chunk := int64(times.Uint64(little)), int(int32(times.Uint64(little)))
		if times.EOF() {
			break
		}
		d.index.Add(avformat.IndexEntry{Time: time, Size: chunk, Key: true})
	}
	if len(d.index) == 0 {
		return
	}
	events := root.open(nameEvents)
	if events == nil {
		return
	}
	last := int64(0)
	for next := d.index; ; {
		chunk, position := events.Uint64(little), int64(events.Uint64(little))
		for ; len(next) > 0 && chunk > uint64(next[0].Size); next = next[1:] {
			next[0].Position = last
		}
		if events.EOF() {
			break
		}
		last = position
	}
	end := &d.index[len(d.index)-1]
	end.Position = last
	s.Duration = end.Time
}

// find returns the stream with a number, or nil.
//
// Parameters:
//   - code: the number.
func (d *demuxer) find(code int) *avformat.Stream {
	if i := slices.IndexFunc(d.in.Streams, func(s *avformat.Stream) bool { return s.Code == code }); i >= 0 {
		return d.in.Streams[i]
	}
	return nil
}

// identifier reads an identifier.
func (d *demuxer) identifier() string { return string(d.Next(identifierSize)) }

// chunk is the header of a part of the timeline.
type chunk struct {
	id   string
	size int
	code int // The number of the stream.
	used int // The number of bytes that the program read.
}

// skip goes to the next chunk.
//
// Parameters:
//   - c: the chunk.
func (d *demuxer) skip(c *chunk) { d.Skip(int64(padded(c.size) - c.used)) }

// nextChunk reads the header of a chunk. If it is not correct, the program continues at the next position in the index.
func (d *demuxer) nextChunk() (*chunk, error) {
	for !d.EOF() {
		c := &chunk{id: d.identifier(), used: chunkHeader}
		c.size = int(int32(d.Uint32(little)))
		if c.size >= chunkHeader && c.size <= math.MaxInt32-7 {
			c.code = int(d.Uint32(little) & 0x7FFF)
			d.Skip(8)
			return c, nil
		}
		if d.EOF() {
			break
		}
		d.in.Warn("a chunk is not correct")
		broken := d.Tell() - identifierSize - 4
		i := slices.IndexFunc(d.index, func(e avformat.IndexEntry) bool { return e.Position > broken })
		if i < 0 {
			return nil, avutil.ErrInvalidData
		}
		if err := d.SeekTo(d.index[i].Position); err != nil {
			return nil, err
		}
		d.time = d.index[i].Time
	}
	return nil, io.EOF
}

// findData reads chunks until it finds the data of a packet.
func (d *demuxer) findData() (*avformat.Stream, *chunk, error) {
	for {
		c, err := d.nextChunk()
		if err != nil {
			return nil, nil, err
		}
		s := d.find(c.code)
		if c.id == guidData && s != nil && c.size > chunkHeader {
			d.seen[s] = true
			return s, c, nil
		}
		if err := d.readChunk(c, s); err != nil {
			return nil, nil, err
		}
		if d.EOF() {
			return nil, nil, io.EOF
		}
		d.skip(c)
	}
}

// findTime reads chunks until it finds a time.
//
// Parameters:
//   - time: the smallest time.
func (d *demuxer) findTime(time int64) error {
	for {
		c, err := d.nextChunk()
		if err != nil {
			return err
		}
		s := d.find(c.code)
		if err := d.readChunk(c, s); err != nil {
			return err
		}
		found := c.id == guidTimestamp && s != nil && d.time != avutil.NoTimestamp && d.time >= time
		if !found && d.EOF() {
			return io.EOF
		}
		d.skip(c)
		if found {
			return nil
		}
	}
}

// readChunk reads the information about a stream. It ignores the chunks that are not important.
//
// Parameters:
//   - c: the chunk.
//   - s: the stream, or nil.
func (d *demuxer) readChunk(c *chunk, s *avformat.Stream) error {
	if c.id == guidDescription && s == nil {
		return d.readDescription(c, nil, 28)
	}
	if s == nil {
		return nil
	}
	switch c.id {
	case guidStream2:
		if !d.seen[s] {
			return d.readDescription(c, s, 12)
		}
	case guidAudioDescriptor, guidCtxADescriptor, guidCSDescriptor, guidStreamIdentifier, guidSubtitle, guidTeletext:
		return d.readDescriptor(c, s)
	case guidAudioType:
		d.Skip(8)
		switch d.Byte() {
		case 2:
			s.Disposition |= avformat.DispositionHearingImpaired
		case 3:
			s.Disposition |= avformat.DispositionVisualImpaired
		}
		c.used += 9
	case guidScrambling:
		d.Skip(12)
		if d.Uint32(little) != 0 {
			d.in.Warn(fmt.Sprintf("the stream %d is encrypted, and it is probably not possible to decode it", s.Index))
		}
		c.used += 16
	case guidProtection:
		d.in.Warn(fmt.Sprintf("the stream %d is encrypted, and it is probably not possible to decode it", s.Index))
	case guidLanguage:
		d.Skip(12)
		var name [3]byte
		if d.Read(name[:]) < len(name) {
			return avutil.ErrInvalidData
		}
		if name[0] != 0 {
			language := untilZero(name[:])
			s.Metadata.Set("language", language)
			if language == "nar" || language == "NAR" { // A narrator describes the pictures.
				s.Disposition |= avformat.DispositionVisualImpaired
			}
		}
		c.used += 15
	case guidTimestamp:
		d.Skip(8)
		d.time = int64(d.Uint64(little))
		c.used += 16
		if d.time == -1 {
			d.time = avutil.NoTimestamp
			break
		}
		d.lastTime = d.time
		if d.epoch == avutil.NoTimestamp || d.time < d.epoch {
			d.epoch = d.time
		}
	}
	return nil
}

// untilZero returns the text before the first zero byte.
//
// Parameters:
//   - b: the bytes.
func untilZero(b []byte) string {
	if i := slices.Index(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

// readDescriptor reads a descriptor of an MPEG transport stream.
//
// Parameters:
//   - c: the chunk.
//   - s: the stream.
func (d *demuxer) readDescriptor(c *chunk, s *avformat.Stream) error {
	const most = 258
	before := 8
	if c.id == guidCtxADescriptor || c.id == guidCSDescriptor {
		before += 6
	}
	d.Skip(int64(before))
	c.used += before
	size := c.size - c.used
	if size < 0 || size > most {
		size = most
	}
	data := make([]byte, size, most)
	if d.Read(data) < size {
		return avutil.ErrInvalidData
	}
	c.used += size
	mpegts.ReadDescriptor(d.in, s, data)
	return nil
}

// readDescription reads the type and the codec of a stream.
//
// Parameters:
//   - c: the chunk.
//   - s: the stream that the function changes, or nil to add a stream.
//   - before: the number of bytes before the identifiers.
func (d *demuxer) readDescription(c *chunk, s *avformat.Stream, before int64) error {
	const between = 12 // The number of bytes between the identifiers of the codec and the header.
	d.Skip(before)
	m := &mediaType{kind: d.identifier(), codec: d.identifier()}
	d.Skip(between)
	m.format = d.identifier()
	m.size = int64(int32(d.Uint32(little)))
	fields := int(before) + 3*identifierSize + between + 4
	if m.size < 0 || m.size > int64(math.MaxInt32-fields-c.used) {
		return avutil.ErrInvalidData
	}
	d.readType(m, s, c.code)
	c.used += fields + int(m.size)
	return nil
}

// mediaType describes the codec of a stream.
type mediaType struct {
	kind, codec, format string
	size                int64 // The number of bytes of the header.
}

// readType reads the header of a codec. It ignores streams with an unknown type.
//
// Parameters:
//   - m: the type.
//   - s: the stream that the function changes, or nil to add a stream.
//   - code: the number of the stream.
func (d *demuxer) readType(m *mediaType, s *avformat.Stream, code int) {
	if m.codec == codecProcessed && m.format == formatProcessed {
		const identifiers = 2 * identifierSize
		if m.size < identifiers {
			d.Skip(m.size)
			return
		}
		d.Skip(m.size - identifiers)
		inner := *m
		inner.codec, inner.format = d.identifier(), d.identifier()
		if d.EOF() {
			return
		}
		d.Skip(-m.size)
		inner.size -= identifiers
		d.readType(&inner, s, code)
		d.Skip(identifiers)
		return
	}
	switch {
	case m.kind == typeAudio:
		d.readAudio(m, d.stream(s, code, avcodec.Audio))
		return
	case m.kind == typeVideo:
		d.readVideo(m, d.stream(s, code, avcodec.Video))
		return
	case m.kind == typePES && m.codec == codecSubtitle:
		d.stream(s, code, avcodec.Subtitle).ID = "dvb_subtitle"
	case m.kind == typeCaptions && m.codec == codecTeletext:
		d.stream(s, code, avcodec.Subtitle).ID = "dvb_teletext"
	case m.kind == typeCaptions && m.codec == codecCaptions:
		d.stream(s, code, avcodec.Subtitle).ID = "eia_608"
	case m.kind == typeSections && m.codec == codecSections:
	default:
		d.in.Warn(fmt.Sprintf("unknown type of a stream: %x, codec %x, format %x", m.kind, m.codec, m.format))
	}
	d.Skip(m.size)
}

// stream prepares a stream for a new description.
//
// Parameters:
//   - s: the stream, or nil to add one.
//   - code: the number of the stream.
//   - kind: the type of the stream.
func (d *demuxer) stream(s *avformat.Stream, code int, kind avcodec.MediaType) *avformat.Stream {
	if s == nil {
		s = d.in.AddStream(avcodec.Parameters{ID: avcodec.None}, avutil.Rational{Num: 1, Den: timeScale})
		s.Code = code
	}
	s.Extradata, s.Type = nil, kind
	s.Parsing = avformat.ParseFull
	return s
}

// readAudio reads the header of an audio codec.
//
// Parameters:
//   - m: the type.
//   - s: the stream.
func (d *demuxer) readAudio(m *mediaType, s *avformat.Stream) {
	if m.format == formatWave {
		var err error
		if s.Parameters, err = riff.ReadWaveHeader(d.Reader, m.size, little, d.in.Warn); err != nil {
			return
		}
	} else {
		d.Skip(m.size)
	}
	if m.codec != codecMPEG1 {
		s.ID = riff.CodecOfIdentifier(m.codec, s.BitsPerCodedSample)
	} else if len(s.Extradata) >= 22 {
		readMPEG1Audio(s)
	}
	if s.ID == avcodec.None {
		d.in.Warn(fmt.Sprintf("unknown codec: %x", m.codec))
	}
}

// readMPEG1Audio reads the additional data of an MPEG-1 audio stream, which is the end of an MPEG1WAVEFORMAT structure.
//
// Parameters:
//   - s: the stream.
func readMPEG1Audio(s *avformat.Stream) {
	switch little.Uint16(s.Extradata) {
	case 1:
		s.ID = "mp1"
	case 2:
		s.ID = "mp2"
	case 4:
		s.ID = "mp3"
	}
	s.BitRate = int64(little.Uint32(s.Extradata[2:]))
	switch little.Uint16(s.Extradata[6:]) {
	case 1, 2, 4:
		s.Layout = avutil.Stereo
	case 8:
		s.Layout = avutil.Mono
	}
}

// readVideo reads the header of a video codec. The aspect ratio in the header is frequently not correct. The additional data for MPEG-2 has
// a header without useful information.
//
// Parameters:
//   - m: the type.
//   - s: the stream.
func (d *demuxer) readVideo(m *mediaType, s *avformat.Stream) {
	size := m.size
	if m.format == formatVideo || m.format == formatMPEG2 {
		const before, bitmapHeader = 72, 40
		d.Skip(before)
		h := riff.ReadBitmapHeader(d.Reader)
		s.Width, s.Height, s.BitsPerCodedSample, s.Tag = h.Width, h.Height, h.BitsPerPixel, h.Tag
		size -= before + bitmapHeader
	}
	d.Skip(size)
	if m.codec == codecMPEG2 {
		s.ID = avcodec.MPEG2Video
	} else if s.ID = avcodec.None; m.codec[4:] == typeVideo[4:] {
		s.ID = avformat.CodecFor(riff.VideoTags, little.Uint32([]byte(m.codec)))
	}
	if s.ID == avcodec.None {
		d.in.Warn(fmt.Sprintf("unknown codec: %x", m.codec))
	}
}

// ReadPacket implements [avformat.Demuxer].
//
// Parameters:
//   - p: receives the packet.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	s, c, err := d.findData()
	if err != nil {
		return err
	}
	if err := d.Reader.ReadPacket(p, c.size-chunkHeader); err != nil {
		return err
	}
	p.Stream, p.PTS = s.Index, d.time
	c.used = c.size
	d.skip(c)
	return nil
}

// Seek implements [avformat.Seeker]. If the index does not contain the time, the function reads the timeline.
//
// Parameters:
//   - time: the time.
//   - flags: the direction.
func (d *demuxer) Seek(_ *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	if flags&avformat.SeekByte != 0 {
		return avutil.ErrUnsupported
	}
	start := int64(0) // The times in the index are relative to the first time.
	if d.epoch != avutil.NoTimestamp {
		start = d.epoch
	}
	if i := d.index.Search(time-start, flags); i >= 0 {
		if err := d.SeekTo(d.index[i].Position); err != nil {
			return err
		}
		d.time = d.index[i].Time + start
		d.lastTime = d.time
		return nil
	}
	var err error
	duration := d.in.Streams[0].Duration
	if d.lastTime == avutil.NoTimestamp || time < d.lastTime {
		err = d.SeekTo(0)
	} else if duration != avutil.NoTimestamp && time-start > duration && len(d.index) > 0 {
		err = d.SeekTo(d.index[len(d.index)-1].Position)
	}
	if err != nil {
		return err
	}
	return d.findTime(time)
}

// metadataReader reads the file with the metadata.
type metadataReader struct {
	*avformat.Reader
	in *avformat.Input
}

// name reads a short text.
func (r *metadataReader) name() string {
	const most = 1023
	text, _ := r.UTF16(math.MaxInt32, little)
	return text[:min(len(text), most)]
}

// read reads all tags.
func (r *metadataReader) read() {
	for !r.EOF() {
		id := string(r.Next(identifierSize))
		kind, size := r.Uint32(little), int64(int32(r.Uint32(little)))
		if size <= 0 {
			break
		}
		if id != guidMetadata {
			r.in.Warn(fmt.Sprintf("the metadata has an unknown identifier %x, and the program ignores the rest", id))
			break
		}
		r.readTag(r.name(), kind, size)
	}
	r.in.Metadata.ToGeneric(asf.MetadataNames)
}

// readTag reads the value of a tag.
//
// Parameters:
//   - name: the name.
//   - kind: the type of the value.
//   - size: the number of bytes.
func (r *metadataReader) readTag(name string, kind uint32, size int64) {
	value := ""
	switch {
	case name == "WM/MediaThumbType":
		r.Skip(size)
		return
	case kind == valueInt32 && size == 4:
		value = strconv.FormatUint(uint64(r.Uint32(little)), 10)
	case kind == valueText:
		if value, _ = r.UTF16(size, little); value == "" {
			return
		}
	case kind == valueBool && size == 4:
		value = strconv.FormatBool(r.Uint32(little) != 0)
	case kind == valueInt64 && size == 8:
		value = describeNumber(name, int64(r.Uint64(little)))
	case kind == valueInt16 && size == 2:
		value = strconv.FormatUint(uint64(r.Uint16(little)), 10)
	case kind == valueIdentifier && size == identifierSize:
		b := r.Next(identifierSize)
		if len(b) < identifierSize {
			return
		}
		value = fmt.Sprintf("%08x-%04x-%04x-%x", little.Uint32(b), little.Uint16(b[4:]), little.Uint16(b[6:]), b[8:])
	case kind == valueBytes && name == "WM/Picture":
		r.readPicture(size)
		return
	default:
		r.in.Warn(fmt.Sprintf("the type %d of the tag %s is not known", kind, name))
		r.Skip(size)
		return
	}
	r.in.Metadata.Set(name, value)
}

// describeNumber returns the text for a number with 64 bits. Different tags have different types of dates.
//
// Parameters:
//   - name: the name of the tag.
//   - value: the number.
func describeNumber(name string, value int64) string {
	const (
		dayMicroseconds = 86_400_000_000
		epoch1601       = 11_644_473_600_000_000 // The microseconds from the year 1601 to the year 1970.
		epoch1          = 719162                 // The days from the year 1 to the year 1970.
		epoch1899       = 25569                  // The days from the last days of the year 1899 to the year 1970.
	)
	switch name {
	case "WM/EncodingTime", "WM/MediaOriginalBroadcastDateTime":
		return avutil.FormatDate(time.UnixMicro(value/10 - epoch1601))
	case "WM/WMRVEncodeTime", "WM/WMRVEndTime":
		return avutil.FormatDate(time.UnixMicro(value/10 - epoch1*dayMicroseconds))
	case "WM/WMRVExpirationDate":
		return avutil.FormatDate(time.UnixMicro(int64((math.Float64frombits(uint64(value)) - epoch1899) * dayMicroseconds)))
	case "WM/WMRVBitrate":
		return fmt.Sprintf("%f", math.Float64frombits(uint64(value)))
	}
	return strconv.FormatInt(value, 10)
}

// readPicture reads a JPEG picture and adds a stream for it.
//
// Parameters:
//   - size: the number of bytes of the tag.
func (r *metadataReader) readPicture(size int64) {
	defer r.SeekTo(r.Tell() + size)
	if r.name() != "image/jpeg" {
		return
	}
	r.Byte() // The type of the picture.
	title := r.name()
	pictureSize := int32(r.Uint32(little))
	var p avcodec.Packet
	if pictureSize == 0 || r.ReadPacket(&p, int(pictureSize)) != nil {
		return
	}
	s := r.in.AddPicture(avcodec.MJPEG, p.Data)
	s.Picture.Position = p.Position
	s.Metadata.Set("title", title)
	s.Code = -1
}

// directory is the root directory of the file system.
type directory struct {
	in   *avformat.Input
	data []byte
}

// open returns a reader for a file, or nil if the file does not exist or is damaged.
//
// Parameters:
//   - name: the name of the file.
func (d *directory) open(name string) *avformat.Reader {
	wanted := make([]byte, 0, 2*len(name))
	for _, c := range []byte(name) {
		wanted = append(wanted, c, 0)
	}
	for data := d.data; len(data) >= directoryHeader+8; {
		entrySize, nameSize := int(little.Uint16(data[16:])), 2*int64(little.Uint32(data[32:]))
		if string(data[:identifierSize]) != guidDirectory || entrySize == 0 || nameSize > int64(len(data)-directoryHeader-8) {
			d.in.Warn("an entry of the directory is not correct, and the program ignores the subsequent entries")
			break
		}
		found, rest := data[directoryHeader:][:nameSize], data[directoryHeader+nameSize:]
		if string(found[:min(len(found), len(wanted))]) == string(wanted) && (len(found) < len(wanted)+2 || little.Uint16(found[len(wanted):]) == 0) {
			f, err := d.openFile(little.Uint32(rest), little.Uint64(data[24:]), little.Uint32(rest[4:]))
			if err != nil {
				d.in.Warn(fmt.Sprintf("the file %q: %v", name, err))
				return nil
			}
			return avformat.NewReader(f)
		}
		data = data[min(entrySize, len(data)):]
	}
	return nil
}

// openFile reads the list of the sectors of a file.
//
// Parameters:
//   - first: the first sector.
//   - length: the number of bytes, and flags.
//   - depth: 0 if the first sector contains data, 1 if it is a list of sectors, and 2 if it is a list of such lists.
func (d *directory) openFile(first uint32, length uint64, depth uint32) (*file, error) {
	if depth > 2 {
		return nil, fmt.Errorf("the depth %d of the list of sectors is not possible", depth)
	}
	f := &file{disk: d.in.Reader, sectors: []uint32{first}, bits: bigSectorBits}
	if length&hasSmallSectors != 0 {
		f.bits = sectorBits
	}
	for range depth {
		var sectors []uint32
		for _, sector := range f.sectors {
			list, err := f.readSectors(sector)
			if err != nil && (sector == first || len(sectors) == 0) {
				return nil, err
			}
			if sectors = append(sectors, list...); err != nil {
				break
			}
		}
		f.sectors = sectors
	}
	if len(f.sectors) == 0 {
		return nil, errors.New("the list of sectors is empty")
	}
	sorted := slices.Sorted(slices.Values(f.sectors))
	if len(slices.Compact(sorted)) < len(f.sectors) {
		return nil, errors.New("the list of sectors contains a sector more than one time")
	}
	f.length = int64(length & lengthMask)
	if most := int64(len(f.sectors)) << f.bits; f.length > most {
		d.in.Warn("the file has not sufficient sectors for its length")
		f.length = most
	}
	return f, nil
}

// file is a file in the file system. It implements [avformat.Resource]. All files use the same reader.
type file struct {
	disk     *avformat.Reader
	sectors  []uint32
	bits     int // The number of bits for the position in a sector.
	position int64
	length   int64
}

// readSectors reads a sector with a list of sectors.
//
// Parameters:
//   - sector: the number of the sector.
func (f *file) readSectors(sector uint32) ([]uint32, error) {
	if err := f.disk.SeekTo(int64(sector) << sectorBits); err != nil {
		return nil, err
	}
	var sectors []uint32
	for range sectorSize / 4 {
		if v := f.disk.Uint32(little); v != 0 {
			sectors = append(sectors, v)
		}
	}
	return sectors, nil
}

// Read implements [io.Reader].
//
// Parameters:
//   - b: receives the data. The function does not read data from more than one sector.
func (f *file) Read(b []byte) (int, error) {
	if f.position < 0 || f.position >= f.length {
		return 0, io.EOF
	}
	offset := f.position & (1<<f.bits - 1)
	size := min(int64(len(b)), f.length-f.position, 1<<f.bits-offset)
	if err := f.disk.SeekTo(int64(f.sectors[f.position>>f.bits])<<sectorBits + offset); err != nil {
		return 0, err
	}
	n := f.disk.Read(b[:size])
	if f.position += int64(n); n == 0 && size > 0 {
		return 0, io.ErrUnexpectedEOF
	}
	return n, nil
}

// Seek implements [io.Seeker].
//
// Parameters:
//   - offset: the number of bytes.
//   - whence: the start position.
func (f *file) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += f.position
	case io.SeekEnd:
		offset += f.length
	}
	f.position = offset
	return offset, nil
}

// Size implements [avformat.Resource].
func (f *file) Size() int64 { return f.length }

// Seekable implements [avformat.Resource].
func (f *file) Seekable() bool { return true }

// Write implements [io.Writer].
func (f *file) Write([]byte) (int, error) { return 0, avutil.ErrUnsupported }

// Close implements [io.Closer]. The input closes the reader.
func (f *file) Close() error { return nil }
