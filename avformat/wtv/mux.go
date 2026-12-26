// Muxer for the recordings of Windows Media Center
// Copyright (c) 2011 Zhentan Feng <spyfeng at gmail dot com>
// Copyright (c) 2011 Peter Ross <pross@xvid.org>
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

// Ported to Go from libavformat/wtvenc.c in FFmpeg 9.1.

package wtv

import (
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/asf"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	guidFileKind = "\x8C\xC3\xD2\xC2\x7E\x9A\xDA\x11\x8B\xF7\x00\x07\xE9\x5E\xAD\x8D"

	firstStream  = 2          // The number of the first stream.
	inIndex      = 0x80000000 // A flag in the number of the stream: the chunk must be in an index chunk.
	isTimestamp  = 0x40000000 // A flag in the number of the stream.
	indexMost    = 10         // The number of chunks for which there is an index chunk.
	syncInterval = 50         // The number of data chunks from one sync chunk to the next one.
	timeInterval = timeScale / 2
	endPosition  = 0x5C // The position of the field with the number of sectors.
)

// indexed is a chunk that the next index chunk must contain.
type indexed struct {
	guid             string
	position, serial int64
	code             uint32
}

// event is a serial number of a chunk with its time or its position.
type event struct{ serial, value int64 }

// muxer writes WTV files. First it writes the timeline, and it keeps the index in memory. At the end it writes the other files.
type muxer struct {
	*avformat.Writer
	out       *avformat.Output
	start     int64 // The position of the timeline.
	serial    int64 // The number of the next chunk.
	last      int64 // The position of the last chunk in the timeline.
	timestamp int64 // The position of the last chunk with a time.
	index     int64 // The position of the first index chunk.
	waiting   []indexed
	times     []event
	positions []event
	end       event   // The largest time.
	packets   []int64 // The number of packets of each stream.
	thumbnail *avcodec.Packet
}

// newMuxer makes a muxer.
//
// Parameters:
//   - out: the output.
func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	return &muxer{Writer: out.Writer, out: out, serial: 1, last: -1, timestamp: -1, packets: make([]int64, len(out.Streams))}, nil
}

// numbers writes a list of numbers with 32 bits.
//
// Parameters:
//   - w: the writer.
//   - values: the numbers.
func numbers(w *avformat.Writer, values ...uint32) {
	for _, v := range values {
		w.Uint32(v)
	}
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	if !m.Seekable() {
		return errors.New("the output must be a file that the program can change")
	}
	m.WriteString(guidFile + guidFileKind)
	numbers(m.Writer, 1, 2, sectorSize, 1<<bigSectorBits)
	m.Zeros(int(sectorSize - m.Tell())) // The trailer changes some of these bytes.
	m.start = m.Tell()

	for i, s := range m.out.Streams {
		if s.ID == avcodec.MJPEG {
			continue // It is the picture of the program.
		}
		w := avformat.NewMemoryWriter()
		numbers(w, 1, 0, 0)
		if err := m.writeType(w, s); err != nil {
			return err
		}
		m.writeLinked(guidStream1, inIndex|1, w.Contents())
		if i == 0 {
			m.writeSync()
		}
	}
	for i, s := range m.out.Streams {
		if s.ID == avcodec.MJPEG {
			continue
		}
		w := avformat.NewMemoryWriter()
		numbers(w, 1, uint32(firstStream+i), 1, 0, 0)
		if err := m.writeType(w, s); err != nil {
			return err
		}
		m.writeLinked(guidDescription, inIndex|uint32(firstStream+i), w.Contents())
		s.SetTimeBase(64, 1, timeScale)
	}
	if len(m.waiting) > 0 {
		m.writeIndex()
	}
	return m.Err()
}

// writeType writes the type and the codec of a stream.
//
// Parameters:
//   - w: the writer.
//   - s: the stream.
func (m *muxer) writeType(w *avformat.Writer, s *avformat.Stream) error {
	kind, format, codec := typeVideo, formatVideo, ""
	header := avformat.NewMemoryWriter()
	switch s.Type {
	case avcodec.Video:
		if codec = riff.IdentifierOf(s.ID, avformat.TagTables{riff.VideoTags}); s.ID == avcodec.MPEG2Video {
			codec, format = codecMPEG2, formatMPEG2
		}
		writeVideo(header, s)
	case avcodec.Audio:
		kind, format, codec = typeAudio, formatWave, riff.IdentifierOf(s.ID, avformat.TagTables{riff.AudioTags})
		options := riff.WaveOptions{Unofficial: m.out.Strict < avutil.ComplianceNormal, Warn: m.out.Warn}
		if riff.WriteWaveHeader(header, &s.Parameters, options) != nil {
			format = formatNone
		}
	default:
		return fmt.Errorf("the stream %d is not possible in WTV files, only audio and video", s.Index)
	}
	if codec == "" {
		return fmt.Errorf("the codec %s is not possible in WTV files", s.ID)
	}
	w.WriteString(kind + codecProcessed)
	w.Zeros(12)
	w.WriteString(formatProcessed)
	w.Uint32(uint32(len(header.Contents()) + 2*identifierSize))
	w.Write(header.Contents())
	w.WriteString(codec + format)
	return nil
}

// writeVideo writes a VIDEOINFOHEADER2 structure. For MPEG-2, it is an MPEG2VIDEOINFO structure.
//
// Parameters:
//   - w: the writer.
//   - s: the stream.
func writeVideo(w *avformat.Writer, s *avformat.Stream) {
	aspect := s.Aspect.Mul(avutil.Rational{Num: s.Width, Den: s.Height})
	duration := int64(0)
	if s.AverageRate.Num != 0 && s.AverageRate.Den != 0 {
		duration = int64(timeScale / s.AverageRate.Float())
	}
	numbers(w, 0, 0, uint32(s.Width), uint32(s.Height), 0, 0, 0, 0, uint32(s.BitRate), 0)
	w.Uint64(uint64(duration))
	numbers(w, 0, 0, uint32(aspect.Num), uint32(aspect.Den), 0, 0)
	riff.WriteBitmapHeader(w, &s.Parameters, riff.BitmapOptions{NoExtradata: true})
	if s.ID == avcodec.MPEG2Video {
		const unknown = math.MaxUint32
		size := (len(s.Extradata) + 3) &^ 3
		numbers(w, 0, uint32(size), unknown, unknown, 0)
		w.Write(s.Extradata)
		w.Zeros(size - len(s.Extradata))
	}
}

// writeChunk writes a chunk with its padding.
//
// Parameters:
//   - id: the type.
//   - code: the number of the stream and the flags.
//   - contents: the contents.
func (m *muxer) writeChunk(id string, code uint32, contents []byte) {
	m.last = m.Tell() - m.start
	m.WriteString(id)
	m.Uint32(uint32(chunkHeader + len(contents)))
	m.Uint32(code)
	m.Uint64(uint64(m.serial))
	m.Write(contents)
	m.Zeros(padded(len(contents)) - len(contents))
	if code&inIndex != 0 && id != guidIndex {
		m.waiting = append(m.waiting, indexed{id, m.last, m.serial, code &^ (inIndex | isTimestamp)})
	}
}

// writeLinked writes a chunk that contains the position of the chunk before it.
//
// Parameters:
//   - id: the type.
//   - code: the number of the stream and the flags.
//   - contents: the contents after the position.
func (m *muxer) writeLinked(id string, code uint32, contents []byte) {
	m.writeChunk(id, code, append(little.AppendUint64(nil, uint64(m.last)), contents...))
	m.serial++
	if len(m.waiting) == indexMost {
		m.writeIndex()
	}
}

// writeIndex writes a chunk with the positions of other chunks.
func (m *muxer) writeIndex() {
	w := avformat.NewMemoryWriter()
	w.Uint64(0)
	for _, c := range m.waiting {
		w.WriteString(c.guid)
		w.Uint64(uint64(c.position))
		numbers(w, c.code, 0)
		w.Uint64(uint64(c.serial))
	}
	m.waiting = m.waiting[:0]
	m.writeLinked(guidIndex, inIndex, w.Contents())
	if m.index == 0 {
		m.index = m.last
	}
}

// writeSync writes a chunk with the positions of the index and of the last time. The other chunks do not have a link to it.
func (m *muxer) writeSync() {
	last := m.last
	var contents []byte
	for _, position := range []int64{m.index, m.timestamp, 0} {
		contents = little.AppendUint64(contents, uint64(position))
	}
	m.writeChunk(guidSync, 0, contents)
	m.serial++
	m.positions = append(m.positions, event{m.serial, m.last})
	m.last = last
}

// lastEvent returns the last element, or an element with zeros.
//
// Parameters:
//   - events: the list.
func lastEvent(events []event) event {
	if len(events) == 0 {
		return event{}
	}
	return events[len(events)-1]
}

// WritePacket implements [avformat.Muxer].
//
// Parameters:
//   - p: the packet.
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	s := m.out.Streams[p.Stream]
	if s.ID == avcodec.MJPEG && m.thumbnail == nil {
		if len(p.Data) > 0 {
			m.thumbnail = p.Share()
		}
		return nil
	}
	if s.ID == avcodec.H264 {
		if err := riff.CheckStartCode(p, m.packets[p.Stream] == 0, m.out.Warn); err != nil {
			return err
		}
	}
	m.packets[p.Stream]++
	if m.serial-lastEvent(m.positions).serial >= syncInterval {
		m.writeSync()
	}
	if p.PTS != avutil.NoTimestamp {
		if p.PTS-lastEvent(m.times).value >= timeInterval {
			m.times = append(m.times, event{m.serial, p.PTS})
		}
		if p.PTS > m.end.value {
			m.end = event{m.serial, p.PTS}
		}
	}
	m.writeTime(s, p)
	m.writeChunk(guidData, uint32(firstStream+p.Stream), p.Data)
	m.serial++
	return m.Err()
}

// writeTime writes the time of the packet that follows.
//
// Parameters:
//   - s: the stream.
//   - p: the packet.
func (m *muxer) writeTime(s *avformat.Stream, p *avcodec.Packet) {
	unknown, time, isKey := p.PTS, p.PTS, int64(0)
	if p.PTS == avutil.NoTimestamp {
		unknown, time = -1, 0
	}
	if s.Type == avcodec.Video && p.Key {
		isKey = 1
	}
	var contents []byte
	for _, v := range []int64{0, unknown, unknown, time, 0, isKey, 0} {
		contents = little.AppendUint64(contents, uint64(v))
	}
	m.writeChunk(guidTimestamp, isTimestamp|uint32(firstStream+p.Stream), contents)
	m.timestamp = m.last
}

// tag is a value in the metadata.
type tag struct {
	name     string
	kind     uint32
	contents []byte
	size     int // As in FFmpeg, the size in the file is too large if the text contains characters that are not ASCII.
}

// textTag makes a tag with a text.
//
// Parameters:
//   - name: the name.
//   - text: the text.
func textTag(name, text string) tag {
	w := avformat.NewMemoryWriter()
	w.UTF16(text)
	return tag{name, valueText, w.Contents(), 2*len(text) + 2}
}

// tags returns the metadata of the file.
func (m *muxer) tags() []tag {
	m.out.NormalizeCreationTime()
	m.out.Metadata.ToNative(asf.MetadataNames)
	var tags []tag
	for name, value := range m.out.Metadata.All() {
		tags = append(tags, textTag(name, value))
	}
	if m.thumbnail != nil {
		const frontCover, jpeg, media = 0x10, 2, "image/jpeg"
		title, _ := m.out.Streams[m.thumbnail.Stream].Metadata.Get("title")
		w := avformat.NewMemoryWriter()
		w.UTF16(media)
		w.Byte(frontCover)
		w.UTF16(title)
		w.Uint32(uint32(len(m.thumbnail.Data)))
		w.Write(m.thumbnail.Data)
		size := 2*len(media) + 2 + 1 + 2*len(title) + 2 + 4 + len(m.thumbnail.Data)
		tags = append(tags, tag{"WM/Picture", valueBytes, w.Contents(), size})
		tags = append(tags, tag{"WM/MediaThumbType", valueInt32, []byte{jpeg, 0, 0, 0}, 4})
	}
	return tags
}

// entry is a file in the root directory.
type entry struct {
	name          string
	inline        []byte // The contents of a small file, which are in the directory. They are nil for other files.
	length        uint64
	sector, depth uint32
}

// writeSectors writes a list of sectors. As in FFmpeg, there is an empty sector after a list that uses all bytes of its last sector.
//
// Parameters:
//   - first: the first sector.
//   - count: the number of sectors.
//   - step: the number of small sectors in each sector.
//
// The result is the sector that contains the list.
func (m *muxer) writeSectors(first uint32, count, step int) uint32 {
	sector := uint32(m.Tell() >> sectorBits)
	for i := range count {
		m.Uint32(first + uint32(i*step))
	}
	m.Zeros(sectorSize - 4*count%sectorSize)
	return sector
}

// finishFile writes the padding and the list of sectors for a file that ends at the current position.
//
// Parameters:
//   - name: the name of the file.
//   - start: the position of the file.
func (m *muxer) finishFile(name string, start int64) (entry, error) {
	const perSector = sectorSize / 4 // The number of sectors in a list.
	length := m.Tell() - start
	e := entry{name: name, length: uint64(length) | 1<<60, sector: uint32(start >> sectorBits)}
	bits := sectorBits
	switch {
	case length <= sectorSize:
	case length <= perSector<<sectorBits:
		e.depth = 1
	case length <= perSector<<bigSectorBits:
		e.depth, bits = 1, bigSectorBits
	case length <= perSector*perSector<<sectorBits:
		e.depth = 2
	case length <= perSector*perSector<<bigSectorBits:
		e.depth, bits = 2, bigSectorBits
	default:
		return e, fmt.Errorf("the output is too large: %d bytes", length)
	}
	if bits == sectorBits {
		e.length |= hasSmallSectors
	}
	count := int(length>>bits) + 1
	m.Zeros(int(int64(count)<<bits - length))
	step := 1 << (bits - sectorBits)
	for range e.depth {
		e.sector = m.writeSectors(e.sector, count, step)
		count, step = (4*count+sectorSize-1)/sectorSize, 1
	}
	return e, nil
}

// writeFile writes a file with numbers or metadata.
//
// Parameters:
//   - name: the name of the file.
//   - write: writes the contents.
func (m *muxer) writeFile(name string, write func()) (entry, error) {
	start := m.Tell()
	write()
	return m.finishFile(name, start)
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	timeline, err := m.finishFile(nameTimeline, m.start)
	if err != nil {
		return err
	}
	var tags []tag
	files := []struct {
		name  string
		write func()
	}{
		{nameEvents, func() {
			for _, e := range m.positions {
				m.Uint64(uint64(e.serial))
				m.Uint64(uint64(e.value))
			}
		}},
		{nameMetadata, func() {
			tags = m.tags()
			for _, t := range tags {
				m.WriteString(guidMetadata)
				numbers(m.Writer, t.kind, uint32(t.size))
				m.UTF16(t.name)
				m.Write(t.contents)
			}
		}},
		{"table.0.redirector.legacy_attrib", func() { // The positions of the tags.
			position := 0
			for _, t := range tags {
				m.Uint64(uint64(position))
				position += identifierSize + 4 + 4 + 2*len(t.name) + 2 + t.size
			}
		}},
		{nameTimes, func() {
			for _, e := range append(slices.Clip(m.times), m.end) {
				m.Uint64(uint64(e.value))
				m.Uint64(uint64(e.serial))
			}
		}},
	}
	entries := make([]entry, len(files))
	for i, f := range files {
		if entries[i], err = m.writeFile(f.name, f.write); err != nil {
			return err
		}
	}
	m.writeRoot([]entry{
		{name: "timeline.table.0.header.Events", inline: tableHeader(96, 0x32)}, entries[0], timeline,
		{name: "table.0.header.legacy_attrib", inline: metadataHeader()}, entries[1], entries[2],
		{name: "table.0.header.time", inline: tableHeader(88, 0x40)}, entries[3],
	})
	return m.Err()
}

// tableHeader returns the contents of a file that describes a table.
//
// Parameters:
//   - size: the number of bytes.
//   - last: the last number.
func tableHeader(size int, last uint64) []byte {
	const entrySize = 0x10
	b := make([]byte, size)
	little.PutUint32(b, entrySize)
	little.PutUint64(b[size-8:], last)
	return b
}

// metadataHeader returns the contents of the file that describes the table with the metadata.
func metadataHeader() []byte {
	const name = "legacy_attrib"
	w := avformat.NewMemoryWriter()
	w.Uint32(math.MaxUint32)
	w.Zeros(12)
	w.Write(encodeName(name))
	w.Zeros(32)
	return w.Contents()
}

// encodeName returns a name with 16 bits for each character, and with padding.
//
// Parameters:
//   - name: the name.
func encodeName(name string) []byte {
	b := make([]byte, padded(2*len(name)))
	for i := range len(name) {
		b[2*i] = name[i]
	}
	return b
}

// writeRoot writes the root directory, and its position at the start of the file.
//
// Parameters:
//   - entries: the files.
func (m *muxer) writeRoot(entries []entry) {
	start := m.Tell()
	for _, e := range entries {
		name := encodeName(e.name)
		contents, length := e.inline, uint64(len(e.inline))|1<<62|1<<60
		if contents == nil {
			contents, length = little.AppendUint32(little.AppendUint32(nil, e.sector), e.depth), e.length
		}
		m.WriteString(guidDirectory)
		m.Uint64(uint64(directoryHeader + len(name) + len(contents)))
		m.Uint64(length)
		numbers(m.Writer, uint32(len(name)/2), 0)
		m.Write(name)
		m.Write(contents)
	}
	size := m.Tell() - start
	m.Zeros(int(sectorSize - size))
	end := m.Tell()
	m.SeekTo(rootPosition)
	numbers(m.Writer, uint32(size), 0, uint32(start>>sectorBits))
	m.SeekTo(endPosition)
	m.Uint32(uint32(end >> sectorBits))
	m.SeekTo(end)
}
