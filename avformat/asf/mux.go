// The muxers for ASF files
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

// Ported to Go from libavformat/asfenc.c in FFmpeg 9.1.

package asf

import (
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/language"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	writtenPreroll = 3100 // The time to fill the buffer of a player, in milliseconds.
	mostParts      = 63   // The number of parts that a packet can have.
	dataHeaderSize = 50   // The size of the data object without its packets.

	// These are the sizes of the header of a packet and of the header of a part. The header of a part is smaller if it is the only
	// part of its packet, because then its size is not necessary.
	writtenHeaderSize = 3 + 2 + 4 + 2
	singleHeaderSize  = 1 + 1 + 4 + 1 + 8
	multiHeaderSize   = singleHeaderSize + 2
)

// These are the types of the chunks in a transmission.
const (
	chunkHeader = 0x4824
	chunkData   = 0x4424
	chunkEnd    = 0x4524
)

// These flags tell which fields a packet has.
const (
	flagParts     = 0x01 // The packet can have more than one part.
	flagPadding8  = 0x08 // The size of the padding has 8 bits.
	flagPadding16 = 0x10 // The size of the padding has 16 bits.
	partSize16    = 0x80 // The size of a part has 16 bits. This flag is in the field with the number of parts.

	// These are the sizes of the fields in the header of a part.
	writtenProperties = 0x01 | 0x0C | 0x10 | 0x40
)

// videoTags lists the usual codes for some codecs in this format.
var videoTags = avformat.ParseTags(`
mpeg4: M4S2 MP4S
msmpeg4v3: MP43
`)

func init() {
	d := descriptor
	d.Extensions, d.Options = []string{"asf", "wmv", "wma"}, []string{"packet_size"}
	for _, streamed := range []bool{false, true} {
		if streamed {
			d.Name = "asf_stream"
		}
		avformat.RegisterMuxer(&avformat.MuxerDescriptor{
			Descriptor: d, AudioCodec: "wmav2", VideoCodec: "msmpeg4v3", GlobalHeader: true,
			Tags: avformat.TagTables{videoTags, riff.VideoTags, riff.AudioTags},
			New: func(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
				return newMuxer(out, options, streamed)
			},
		})
	}
}

// indexRange is a part of the index with equal entries. The index has one entry for each second.
type indexRange struct {
	start, end int // The first second, and the first second after the range.
	entry      indexEntry
}

// indexEntry tells where a key frame is.
type indexEntry struct {
	packet   uint32 // The number of the packet in which the frame starts.
	count    uint16 // The number of packets that the frame fills.
	position int64
}

// muxer writes ASF files.
type muxer struct {
	out        *avformat.Output
	streamed   bool // Write the chunks of a transmission.
	sequence   uint32
	packetSize int
	created    int64 // In microseconds since 1970.

	languages      []string
	streamLanguage []int  // The position of the language of each stream, or [noLanguage].
	objects        []byte // The number of the next media object of each stream.

	packets    int64
	duration   int64 // In units of [ticks].
	dataObject int64 // The position of the data object.

	// These fields are the state of the present packet.
	payload    *avformat.Writer
	multi      bool // The packet can have more than one part.
	left       int  // The number of bytes that the headers and the data of the parts do not use.
	parts      int
	start, end int64 // The first time and the last time, or -1.

	index       []indexRange
	next        indexEntry
	nextSecond  int
	lastSecond  int
	mostPackets uint16
}

// newMuxer implements the function New of the descriptors.
//
// Parameters:
//   - out: the output.
//   - options: the options.
//   - streamed: write the chunks of a transmission.
func newMuxer(out *avformat.Output, options *avutil.Options, streamed bool) (avformat.Muxer, error) {
	m := &muxer{
		out: out, streamed: streamed, packetSize: options.Int("packet_size", 3200, 100, 65536), payload: avformat.NewMemoryWriter(),
		start: -1, end: -1,
	}
	if len(out.Streams) >= streamCount {
		return nil, fmt.Errorf("ASF can only handle %d streams", streamCount-1)
	}
	out.WaitForAll()
	out.Metadata.ToNative(MetadataNames)
	if text, found := out.Metadata.Get("creation_time"); found {
		if date, err := avutil.ParseDate(text); err == nil {
			m.created = date.UnixMicro()
		} else {
			out.Warn("Failed to parse creation_time " + text)
		}
		out.Metadata.Delete("creation_time")
	}
	for _, s := range out.Streams {
		s.SetTimeBase(32, 1, 1000)
		m.objects = append(m.objects, 1)
	}
	m.findLanguages()
	return m, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	for _, s := range m.out.Streams {
		if s.Tag == 0 {
			return fmt.Errorf("codec %s has no code in ASF", s.ID)
		}
	}
	return m.writeHeader(0, dataHeaderSize)
}

// chunk writes the header of a chunk of a transmission.
//
// Parameters:
//   - w: the writer.
//   - kind: the type of the chunk.
//   - size: the number of bytes after the header.
//   - flags: a value for the player.
func (m *muxer) chunk(w *avformat.Writer, kind uint16, size int, flags uint16) {
	w.Uint16(kind)
	w.Uint16(uint16(size + 8))
	w.Uint32(m.sequence)
	w.Uint16(flags)
	w.Uint16(uint16(size + 8))
	m.sequence++
}

// writePacket writes the present packet and prepares the next packet.
func (m *muxer) writePacket() {
	w := m.out.Writer
	if m.streamed {
		m.chunk(w, chunkData, m.packetSize, 0)
	}
	padding := m.left - writtenHeaderSize
	flags := byte(0)
	if m.multi {
		padding--
		flags = flagParts
	}
	used := m.payload.Contents()
	w.Byte(usualCorrection)
	w.Zeros(2)
	switch {
	case padding >= 256:
		w.Byte(flags | flagPadding16)
	case padding > 0:
		w.Byte(flags | flagPadding8)
	default:
		w.Byte(flags)
	}
	w.Byte(writtenProperties)
	switch {
	case padding >= 256:
		padding -= 2
		w.Uint16(uint16(padding))
	case padding > 0:
		padding--
		w.Byte(byte(padding))
	}
	w.Uint32(uint32(m.start))
	w.Uint16(uint16(m.end - m.start))
	if m.multi {
		w.Byte(byte(m.parts) | partSize16)
	}
	w.Write(used)
	w.Zeros(padding)

	m.packets++
	m.payload.Reset()
	m.parts, m.start, m.end = 0, -1, -1
}

// object returns the bytes of an object of the header, with its identifier and its size.
//
// Parameters:
//   - id: the identifier.
//   - write: a function that writes the contents.
func object(id string, write func(w *avformat.Writer)) []byte {
	w := avformat.NewMemoryWriter()
	w.WriteString(id)
	w.Uint64(0) // The size.
	write(w)
	b := w.Contents()
	little.PutUint64(b[len(id):], uint64(len(b)))
	return b
}

// findLanguages makes the list of languages.
func (m *muxer) findLanguages() {
	for _, s := range m.out.Streams {
		number := noLanguage
		if name, found := s.Metadata.Get("language"); found {
			number = 0 // As in FFmpeg, a language without a short name is the same as the first language.
			if short := language.Convert(name, language.Short); short != "" {
				if number = slices.Index(m.languages, short); number < 0 {
					number = len(m.languages)
					m.languages = append(m.languages, short)
				}
			}
		}
		m.streamLanguage = append(m.streamLanguage, number)
	}
}

// writeHeader writes the header. The program writes it again at the end if the output is seekable.
//
// Parameters:
//   - fileSize: the size of the file, or zero if it is not known.
//   - dataSize: the size of the data object.
func (m *muxer) writeHeader(fileSize, dataSize int64) error {
	out, w := m.out, avformat.NewMemoryWriter()
	objects := 3 + len(out.Streams)
	w.Write(object(guidFile, func(w *avformat.Writer) { m.writeFile(w, fileSize) }))
	w.Write(object(guidExtension, m.writeExtension))
	if m.hasContent() {
		w.Write(object(guidContent, m.writeContent))
		objects++
	}
	if out.Metadata.Len() > 0 {
		w.Write(object(guidExtendedContent, m.writeExtendedContent))
		objects++
	}
	if !m.streamed && len(out.Chapters) > 0 {
		w.Write(object(guidMarkers, m.writeMarkers))
	}
	for _, s := range out.Streams {
		var err error
		w.Write(object(guidStream, func(w *avformat.Writer) { err = m.writeStream(w, s) }))
		if err != nil {
			return err
		}
	}
	w.Write(object(guidCodecs, m.writeCodecs))

	file := out.Writer
	size := objectHeaderSize + 6 + len(w.Contents())
	if m.streamed {
		m.chunk(file, chunkHeader, size+dataHeaderSize, 0x0C00)
	}
	file.WriteString(guidHeader)
	file.Uint64(uint64(size))
	file.Uint32(uint32(objects))
	file.Byte(1)
	file.Byte(2)
	file.Write(w.Contents())

	m.dataObject = file.Tell()
	file.WriteString(guidData)
	file.Uint64(uint64(dataSize))
	file.WriteString(guidNone)
	file.Uint64(uint64(m.packets))
	file.Byte(1)
	file.Byte(1)
	return nil
}

// writeFile writes the properties of the file.
//
// Parameters:
//   - w: the writer.
//   - size: the size of the file.
func (m *muxer) writeFile(w *avformat.Writer, size int64) {
	bitRate := uint32(0)
	for _, s := range m.out.Streams {
		bitRate += uint32(s.BitRate)
	}
	if bitRate == 0 {
		bitRate = math.MaxUint32
	}
	w.WriteString(guidNone)
	w.Uint64(uint64(size))
	w.Uint64(uint64((m.created + epoch) * 10))
	w.Uint64(uint64(m.packets))
	w.Uint64(uint64(m.duration + writtenPreroll*ticksPerMillisecond))
	w.Uint64(uint64(m.duration))
	w.Uint64(writtenPreroll)
	if m.seekable() {
		w.Uint32(2)
	} else {
		w.Uint32(3)
	}
	w.Uint32(uint32(m.packetSize))
	w.Uint32(uint32(m.packetSize))
	w.Uint32(bitRate)
}

// seekable tells if the muxer can write the header again.
func (m *muxer) seekable() bool { return !m.streamed && m.out.Writer.Seekable() }

// writeExtension writes the objects that are not in the first version of the format.
//
// Parameters:
//   - w: the writer.
func (m *muxer) writeExtension(w *avformat.Writer) {
	objects := avformat.NewMemoryWriter()
	if len(m.languages) > 0 {
		objects.Write(object(guidLanguages, func(w *avformat.Writer) {
			w.Uint16(uint16(len(m.languages)))
			for _, name := range m.languages {
				w.Byte(6)
				w.UTF16(name)
			}
		}))
		m.writeExclusion(objects)
		for i := range m.out.Streams {
			if m.streamLanguage[i] != noLanguage {
				objects.Write(object(guidExtendedStream, func(w *avformat.Writer) { m.writeExtendedStream(w, i) }))
			}
		}
	}
	var aspects []*avformat.Stream
	for _, s := range m.out.Streams {
		if s.Type == avcodec.Video && s.SampleAspect.Num > 0 && s.SampleAspect.Den > 0 {
			aspects = append(aspects, s)
		}
	}
	if len(aspects) > 0 {
		objects.Write(object(guidMetadata, func(w *avformat.Writer) {
			w.Uint16(uint16(2 * len(aspects)))
			for _, s := range aspects {
				writeNumber(w, s, "AspectRatioX", s.SampleAspect.Num)
				writeNumber(w, s, "AspectRatioY", s.SampleAspect.Den)
			}
		}))
	}
	w.WriteString(guidExtensionKind)
	w.Uint16(6)
	w.Uint32(uint32(len(objects.Contents())))
	w.Write(objects.Contents())
}

// writeNumber writes a number to the metadata of a stream.
//
// Parameters:
//   - w: the writer.
//   - s: the stream.
//   - name: the name of the value. It has 12 letters.
//   - value: the number.
func writeNumber(w *avformat.Writer, s *avformat.Stream, name string, value int) {
	w.Uint16(0)
	w.Uint16(uint16(s.Index + 1))
	w.Uint16(uint16(2 * (len(name) + 1)))
	w.Uint16(valueUint32)
	w.Uint32(4)
	w.UTF16(name)
	w.Uint32(uint32(value))
}

// writeExclusion writes the object that tells the player to select one of the languages of the audio.
//
// Parameters:
//   - w: the writer.
func (m *muxer) writeExclusion(w *avformat.Writer) {
	groups := make([][]int, len(m.languages)) // The numbers of the audio streams with each language.
	used := 0
	for i, s := range m.out.Streams {
		if number := m.streamLanguage[i]; s.Type == avcodec.Audio && number != noLanguage {
			if len(groups[number]) == 0 {
				used++
			}
			groups[number] = append(groups[number], i+1)
		}
	}
	if used < 2 {
		return
	}
	w.Write(object(guidExclusion, func(w *avformat.Writer) {
		w.WriteString(guidByLanguage)
		w.Uint16(uint16(used))
		for _, group := range groups {
			if len(group) == 0 {
				continue
			}
			w.Uint16(uint16(len(group)))
			for _, number := range group {
				w.Uint16(uint16(number))
			}
		}
	}))
}

// writeExtendedStream writes the object with the language of a stream.
//
// Parameters:
//   - w: the writer.
//   - i: the position of the stream.
func (m *muxer) writeExtendedStream(w *avformat.Writer, i int) {
	const bufferTime = 5000 // In milliseconds.
	w.Zeros(8 + 8)          // The start and the end.
	for range 2 {           // The usual values and the largest values.
		w.Uint32(uint32(m.out.Streams[i].BitRate))
		w.Uint32(bufferTime)
		w.Uint32(0)
	}
	w.Uint32(0) // The largest media object.
	flags := uint32(0)
	if m.seekable() {
		flags = 2
	}
	w.Uint32(flags)
	w.Uint16(uint16(i + 1))
	w.Uint16(uint16(m.streamLanguage[i]))
	w.Zeros(8 + 2 + 2) // The duration of a frame, and the numbers of names and extensions.
}

// contentNames lists the tags of the object with the usual metadata.
var contentNames = [...]string{"title", "author", "copyright", "comment", "rating"}

// hasContent tells if the file has usual metadata.
func (m *muxer) hasContent() bool {
	return slices.ContainsFunc(contentNames[:], func(name string) bool {
		_, found := m.out.Metadata.Get(name)
		return found
	})
}

// writeContent writes the usual metadata.
//
// Parameters:
//   - w: the writer.
func (m *muxer) writeContent(w *avformat.Writer) {
	texts := avformat.NewMemoryWriter()
	for _, name := range contentNames {
		size := 0
		if text, found := m.out.Metadata.Get(name); found {
			size = texts.UTF16(text)
		}
		w.Uint16(uint16(size))
	}
	w.Write(texts.Contents())
}

// writeExtendedContent writes all metadata.
//
// Parameters:
//   - w: the writer.
func (m *muxer) writeExtendedContent(w *avformat.Writer) {
	w.Uint16(uint16(m.out.Metadata.Len()))
	for key, value := range m.out.Metadata.All() {
		writeText(w, key)
		w.Uint16(valueText)
		writeText(w, value)
	}
}

// writeText writes a text after its size.
//
// Parameters:
//   - w: the writer.
//   - text: the text.
func writeText(w *avformat.Writer, text string) {
	b := avformat.NewMemoryWriter()
	w.Uint16(uint16(b.UTF16(text)))
	w.Write(b.Contents())
}

// writeMarkers writes the chapters.
//
// Parameters:
//   - w: the writer.
func (m *muxer) writeMarkers(w *avformat.Writer) {
	w.WriteString(guidMarkersKind)
	w.Uint32(uint32(len(m.out.Chapters)))
	w.Uint16(0)
	w.Uint16(0) // The size of the name.
	for _, c := range m.out.Chapters {
		start := avutil.RescaleTime(c.Start, c.TimeBase, ticks)
		seconds, position := m.findPacket(start)
		title := avformat.NewMemoryWriter()
		if text, found := c.Metadata.Get("title"); found {
			title.UTF16(text)
		}
		size := len(title.Contents())
		w.Uint64(uint64(position))
		w.Uint64(uint64(start + writtenPreroll*ticksPerMillisecond))
		w.Uint16(uint16(12 + size))
		// This is the time to send the packet in milliseconds. As in FFmpeg, it is not correct after 214 seconds.
		w.Uint32(uint32(int32(uint32(seconds*ticksPerSecond)) / ticksPerMillisecond))
		w.Uint32(0)
		w.Uint32(uint32(size / 2))
		w.Write(title.Contents())
	}
}

// writeStream writes the format of a stream.
//
// Parameters:
//   - w: the writer.
//   - s: the stream.
func (m *muxer) writeStream(w *avformat.Writer, s *avformat.Stream) error {
	if s.Type != avcodec.Audio {
		w.WriteString(guidVideo)
		w.WriteString(guidNoConcealment)
		w.Uint64(0)
		w.Uint32(uint32(51 + len(s.Extradata))) // The size of the format.
		w.Uint32(0)                             // The size of the error correction data.
		w.Uint16(uint16(s.Index + 1))
		w.Uint32(0)
		w.Uint32(uint32(s.Width))
		w.Uint32(uint32(s.Height))
		w.Byte(2)
		w.Uint16(uint16(40 + len(s.Extradata)))
		riff.WriteBitmapHeader(w, &s.Parameters, riff.BitmapOptions{NoPalette: true})
		return nil
	}
	format := avformat.NewMemoryWriter()
	options := riff.WaveOptions{Extended: true, Unofficial: m.out.Strict < avutil.ComplianceNormal, Warn: m.out.Warn}
	if err := riff.WriteWaveHeader(format, &s.Parameters, options); err != nil {
		return err
	}
	w.WriteString(guidAudio)
	w.WriteString(guidSpreadAudio)
	w.Uint64(0)
	w.Uint32(uint32(len(format.Contents())))
	w.Uint32(8)
	w.Uint16(uint16(s.Index + 1))
	w.Uint32(0)
	w.Write(format.Contents())
	// The error correction does not change the positions of the data.
	block := uint16(s.BlockAlign)
	if s.ID == "adpcm_g726" || s.BlockAlign == 0 {
		block = 0x0190
	}
	w.Byte(1)
	w.Uint16(block)
	w.Uint16(block)
	w.Uint16(1)
	w.Byte(0)
	return nil
}

// writeCodecs writes the names of the codecs.
//
// Parameters:
//   - w: the writer.
func (m *muxer) writeCodecs(w *avformat.Writer) {
	w.WriteString(guidCodecsKind)
	w.Uint32(uint32(len(m.out.Streams)))
	for _, s := range m.out.Streams {
		kind := uint16(math.MaxUint16)
		switch s.Type {
		case avcodec.Audio:
			kind = 2
		case avcodec.Video:
			kind = 1
		}
		w.Uint16(kind)
		name := string(s.ID)
		if s.ID == "wmav2" {
			name = "Windows Media Audio V8"
		}
		text := avformat.NewMemoryWriter()
		if name != "" {
			text.UTF16(name)
		}
		w.Uint16(uint16(len(text.Contents()) / 2))
		w.Write(text.Contents())
		w.Uint16(0) // The size of the description.
		if s.Type == avcodec.Audio {
			w.Uint16(2)
			w.Uint16(uint16(s.Tag))
		} else {
			w.Uint16(4)
			w.Uint32(s.Tag)
		}
	}
}

// writePartHeader writes the header of a part of a media object.
//
// Parameters:
//   - stream: the position of the stream.
//   - key: the media object is a key frame.
//   - time: the time in milliseconds.
//   - size: the size of the media object.
//   - offset: the position of the part in the media object.
//   - length: the size of the part.
func (m *muxer) writePartHeader(stream int, key bool, time int64, size, offset, length int) {
	w, number := m.payload, byte(stream+1)
	if key {
		number |= 0x80
	}
	w.Byte(number)
	w.Byte(m.objects[stream])
	w.Uint32(uint32(offset))
	w.Byte(8) // The number of bytes that each part repeats: the size and the time.
	w.Uint32(uint32(size))
	w.Uint32(uint32(time + writtenPreroll))
	if m.multi {
		w.Uint16(uint16(length))
	}
}

// writeObject writes a media object to one or more packets.
//
// Parameters:
//   - p: the packet with the media object.
//   - key: the media object is a key frame.
func (m *muxer) writeObject(p *avcodec.Packet, key bool) {
	const mostHeaders = writtenHeaderSize + 1 + 2*multiHeaderSize // The size of the headers of a packet with two parts.
	audio := m.out.Streams[p.Stream].Type == avcodec.Audio
	for offset := 0; offset < len(p.Data); {
		rest := p.Data[offset:]
		var space int
		if m.start == -1 {
			space = m.packetSize - mostHeaders
			if m.multi = len(rest) < space; m.multi {
				space--
			} else {
				space = m.packetSize - writtenHeaderSize - singleHeaderSize
			}
			m.left, m.start = m.packetSize, p.DTS
		} else {
			space = m.left - multiHeaderSize - writtenHeaderSize - 1
			// Do not divide a small audio frame. The duration of a packet has 16 bits.
			if space < len(rest) && audio || p.DTS > m.start+math.MaxUint16 {
				m.writePacket()
				continue
			}
		}
		if space > 0 {
			switch size := len(rest); {
			case size > space:
				rest = rest[:space]
			case size == space-1:
				rest = rest[:space-2] // The size of the padding needs one more byte.
			}
			m.writePartHeader(p.Stream, key, p.DTS, len(p.Data), offset, len(rest))
			m.payload.Write(rest)
			m.left = m.packetSize - len(m.payload.Contents())
			m.end = p.DTS
			m.parts++
			offset += len(rest)
		}
		if !m.multi || m.left <= multiHeaderSize+writtenHeaderSize+1 || m.parts == mostParts {
			m.writePacket()
		}
	}
	m.objects[p.Stream]++
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	time := p.PTS
	if time == avutil.NoTimestamp {
		time = p.DTS
	}
	if time < -writtenPreroll || time > (math.MaxInt32-3)/ticksPerMillisecond*ticksPerSecond-writtenPreroll {
		return fmt.Errorf("invalid time %d: %w", time, avutil.ErrInvalidData)
	}
	time *= ticksPerMillisecond
	m.duration = max(m.duration, time+p.Duration*ticksPerMillisecond)
	entry := indexEntry{packet: uint32(m.packets), position: m.out.Writer.Tell()}
	first := m.packets
	key := p.Key && m.out.Streams[p.Stream].Type != avcodec.Audio
	m.writeObject(p, key)

	m.lastSecond = int((writtenPreroll*ticksPerMillisecond + time + ticksPerSecond - 1) / ticksPerSecond)
	if key && !m.streamed {
		entry.count = uint16(m.packets - first)
		m.addIndex(m.lastSecond, entry)
	}
	return nil
}

// addIndex adds a key frame to the index.
//
// Parameters:
//   - second: the time of the key frame.
//   - entry: the position of the key frame.
func (m *muxer) addIndex(second int, entry indexEntry) {
	if m.nextSecond == 0 {
		m.next = entry
	}
	// The time can be before the time of the last key frame. Then the new entries replace the old entries.
	m.index = slices.DeleteFunc(m.index, func(r indexRange) bool { return r.start >= second })
	if n := len(m.index); n > 0 {
		m.index[n-1].end = min(m.index[n-1].end, second)
	}
	if second > m.nextSecond {
		m.index = append(m.index, indexRange{start: m.nextSecond, end: second, entry: m.next})
	}
	m.next, m.nextSecond = entry, second
	m.mostPackets = max(m.mostPackets, entry.count)
}

// findPacket finds the packet before a time in the index.
//
// Parameters:
//   - time: the time in units of [ticks].
//
// The result is the time of the packet in seconds, and its position.
func (m *muxer) findPacket(time int64) (seconds int, position int64) {
	position = m.dataObject + dataHeaderSize
	for _, r := range m.index {
		if time <= int64(r.start)*ticksPerSecond {
			break
		}
		seconds, position = r.start, r.entry.position
	}
	return seconds, position
}

// writeIndex writes the index.
//
// Parameters:
//   - w: the writer.
func (m *muxer) writeIndex(w *avformat.Writer) {
	w.WriteString(guidNone)
	w.Uint64(ticksPerSecond) // The time between two entries.
	w.Uint32(uint32(m.mostPackets))
	w.Uint32(uint32(m.nextSecond))
	for _, r := range m.index {
		for range r.end - r.start {
			w.Uint32(r.entry.packet)
			w.Uint16(r.entry.count)
		}
	}
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	w := m.out.Writer
	if len(m.payload.Contents()) > 0 {
		m.writePacket()
	}
	end := w.Tell()
	if !m.streamed && m.nextSecond != 0 {
		m.addIndex(m.lastSecond+1, indexEntry{})
		w.Write(object(guidIndex, m.writeIndex))
	}
	if !m.seekable() {
		m.chunk(w, chunkEnd, 0, 0)
		return nil
	}
	size := w.Tell()
	w.SeekTo(0)
	return m.writeHeader(size, end-m.dataObject)
}
