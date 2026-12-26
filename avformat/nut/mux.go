// NUT muxer
// Copyright (c) 2004-2007 Michael Niedermayer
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

// Ported to Go from libavformat/nutenc.c in FFmpeg 9.1.

package nut

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "nut", LongName: "NUT", Extensions: []string{"nut"}, Options: []string{"syncpoints", "write_index"},
		},
		AudioCodec: avcodec.MP2, VideoCodec: "mpeg4", Tags: tags, GlobalHeader: true, VariableRate: true, New: newMuxer,
	})
}

// muxer writes a NUT file.
type muxer struct {
	container
	out        *avformat.Output
	writeIndex bool
	chapters   []int // The position of the time base of each chapter in the list of the file.
	started    bool  // The file has a synchronization point.

	// These fields are for the index at the end of the file.
	points    []int64   // The positions of the synchronization points.
	keyFrames [][]int64 // For each stream, the time of the first key frame before each synchronization point.
	last      int64     // The highest time.
	lastBase  int       // The position of the time base of the highest time, or -1.
}

// newMuxer makes a muxer.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{out: out, lastBase: -1}
	m.mode = avutil.Flags(options, "syncpoints", 0,
		map[string]syncMode{"default": 0, "none": syncNone, "timestamped": syncTimestamped})
	m.writeIndex = options.Bool("write_index", true)
	m.version = stableVersion
	if m.mode != 0 {
		m.version = stableVersion + 1
		if out.Strict > avutil.ComplianceExperimental {
			return nil, fmt.Errorf("nut: the additional syncpoint modes require version %d, which is not final; use the option -strict experimental", m.version)
		}
	}
	const maxDistance = 1<<15 - 1
	m.maxDistance = maxDistance
	for _, s := range out.Streams {
		base := chooseTimeBase(s)
		s.SetTimeBase(64, int64(base.Num), int64(base.Den))
		state := streamState{base: m.addBase(base), shift: 14, maxDistance: int64(max(base.Den, base.Num) / base.Num)}
		if 1000*base.Num >= base.Den {
			state.shift = 7
		}
		m.states = append(m.states, state)
	}
	for _, c := range out.Chapters {
		m.chapters = append(m.chapters, m.addBase(c.TimeBase))
	}
	m.keyFrames = make([][]int64, len(out.Streams))
	m.prefixes = [][]byte{
		nil, []byte("\x00\x00\x01"), []byte("\x00\x00\x01\xB6"), // MPEG video.
		[]byte("\xFF\xFA"), []byte("\xFF\xFB"), []byte("\xFF\xFC"), []byte("\xFF\xFD"), // MPEG audio, layer 3 and layer 2.
	}
	m.buildCodes()
	return m, nil
}

// chooseTimeBase returns the time base for a stream. It can represent all times, and it has at least 48000 units for each
// second.
//
// Parameters:
//   - s: the stream.
func chooseTimeBase(s *avformat.Stream) avutil.Rational {
	if s.Type == avcodec.Audio && s.SampleRate != 0 {
		return avutil.Rational{Num: 1, Den: s.SampleRate}
	}
	const precision = 48000
	base := s.TimeBase
	for _, factor := range [...]int{2, 3, 5, 7, 9, 11, 13} {
		for base.Den/base.Num < precision && base.Num%factor == 0 {
			base.Num /= factor
		}
	}
	for base.Den/base.Num < precision && base.Den < 1<<24 {
		base.Den <<= 1
	}
	return base
}

// addBase returns the position of a time base in the list of the file. It adds the time base if it is not there.
//
// Parameters:
//   - base: the time base.
func (m *muxer) addBase(base avutil.Rational) int {
	i := slices.Index(m.bases, base)
	if i < 0 {
		i = len(m.bases)
		m.bases = append(m.bases, base)
	}
	return i
}

// isFrameSize tells if a frame of MPEG-1 audio can have a size.
//
// Parameters:
//   - p: the format of the stream.
//   - size: the number of bytes.
func isFrameSize(p *avcodec.Parameters, size int) bool {
	h := mpegaudio.Header{Layer: 2}
	if p.ID == avcodec.MP3 {
		h.Layer = 3
	}
	switch { // Find the nearest sample rate.
	case p.SampleRate < (32000+44100)/2:
		h.RateIndex = 2
	case p.SampleRate >= (44100+48000)/2:
		h.RateIndex = 1
	}
	for h.BitRateIndex = 1; h.BitRateIndex <= mpegaudio.LastBitRate; h.BitRateIndex++ {
		for _, h.Padding = range [...]bool{false, true} {
			if frame, err := mpegaudio.ParseHeader(h.Encode()); err == nil && frame.FrameSize == size {
				return true
			}
		}
	}
	return false
}

// prefixFor returns the number of the prefix that most frames of an audio stream have, or zero.
//
// Parameters:
//   - p: the format of the stream.
//   - size: the number of bytes in the frame, or -1 if it is not known.
func (m *muxer) prefixFor(p *avcodec.Parameters, size int) uint8 {
	const lowestRate = (24000 + 32000) / 2 // The prefixes are only for MPEG-1.
	if p.ID != avcodec.MP2 && p.ID != avcodec.MP3 || p.SampleRate < lowestRate || size > largeHeader ||
		size > 0 && !isFrameSize(p, size) {
		return 0
	}
	prefix := "\xFF\xFD" // Layer 2 without a checksum.
	if p.ID == avcodec.MP3 {
		prefix = "\xFF\xFB"
	}
	return uint8(slices.IndexFunc(m.prefixes, func(b []byte) bool { return string(b) == prefix }))
}

// buildCodes fills the table for the first byte of a frame. Each stream gets an equal part of the table.
func (m *muxer) buildCodes() {
	const first, end = 1, 254
	streams := m.out.Streams
	manyStreams := len(streams) > 2
	start := first
	m.codes[start] = frameCode{flags: flagCoded, multiple: 1, delta: 1} // This row is sufficient for each possible frame.
	start++
	if manyStreams {
		m.codes[start] = frameCode{flags: flagStream | flagSize | flagCodedTime, multiple: 1}
		start++
	}
	const fewestRows = 6
	count := min(len(streams), (end-start)/fewestRows)
	for i := range count {
		m.buildStreamCodes(streams[i], m.codes[start+(end-start)*i/count:start+(end-start)*(i+1)/count], manyStreams)
	}
	// The headers use the code N.
	copy(m.codes['N'+1:], m.codes['N':len(m.codes)-1])
	for _, i := range [...]int{0, 'N', len(m.codes) - 1} {
		m.codes[i].flags = flagInvalid
	}
}

// buildStreamCodes fills the part of the table for one stream.
//
// Parameters:
//   - s: the stream.
//   - rows: the part of the table.
//   - manyStreams: true if the file has more than two streams.
func (m *muxer) buildStreamCodes(s *avformat.Stream, rows []frameCode, manyStreams bool) {
	isAudio := s.Type == avcodec.Audio
	next := 0
	// add writes the next row. All packets of audio are key frames.
	add := func(row frameCode, key bool) {
		if row.stream = s.Index; key {
			row.flags |= flagKey
		}
		rows[next] = row
		next++
	}
	usualPrefix := uint8(0)
	duration := int64(1) // The usual time between two frames.
	if isAudio {
		usualPrefix = m.prefixFor(&s.Parameters, -1)
		if duration = s.SamplesIn(0); duration == 0 && s.ID == avcodec.Vorbis {
			duration = 64
		}
	} else if s.AverageRate.Num != 0 {
		frame := s.AverageRate.Inverse().Mul(m.bases[m.states[s.Index].base].Inverse())
		if duration = 1; frame.Den == 1 && frame.Num > 0 {
			duration = int64(frame.Num)
		}
	}
	duration = max(duration, 1)

	if !isAudio || !manyStreams {
		add(frameCode{flags: flagSize | flagCodedTime, multiple: 1, prefix: usualPrefix}, false)
	}
	add(frameCode{flags: flagSize | flagCodedTime, multiple: 1, prefix: usualPrefix}, true)
	if isAudio {
		size := int64(s.BlockAlign)
		if size <= 0 {
			size = s.SamplesIn(0) * s.BitRate / int64(8*s.SampleRate)
		}
		for _, delta := range [...]int64{0, duration} {
			for _, padding := range [...]int64{0, 1} {
				add(frameCode{
					multiple: uint16(size + 2), low: uint16(size + padding), delta: int16(delta), prefix: m.prefixFor(&s.Parameters, int(int32(size+padding))),
				}, true)
			}
		}
	} else {
		add(frameCode{flags: flagSize, multiple: 1, delta: int16(duration)}, true)
	}

	// The other rows have a part of the size and the most frequent times.
	steps := []int64{1}
	switch {
	case s.VideoDelay != 0:
		steps = []int64{-2, -1, 1, 3, 4}
	case s.ID == avcodec.Vorbis:
		steps = []int64{2, 9, 16}
	}
	rows = rows[next:]
	for i, step := range steps {
		part := rows[len(rows)*i/len(steps) : len(rows)*(i+1)/len(steps)]
		next, rows := 0, part
		for low := range rows {
			row := frameCode{
				flags: flagSize, stream: s.Index, multiple: uint16(len(rows)), low: uint16(low), delta: int16(step * duration), prefix: usualPrefix,
			}
			if isAudio {
				row.flags |= flagKey
			}
			rows[next] = row
			next++
		}
	}
}

// appendNumber adds a number to a slice. Each byte has 7 bits.
//
// Parameters:
//   - dst: the slice.
//   - number: the number.
func appendNumber(dst []byte, number uint64) []byte {
	for i := numberLength(number) - 1; i > 0; i-- {
		dst = append(dst, byte(number>>(7*i))|0x80)
	}
	return append(dst, byte(number&0x7F))
}

// numberLength returns the number of bytes that a number needs.
//
// Parameters:
//   - number: the number.
func numberLength(number uint64) int { return max((bits.Len64(number)+6)/7, 1) }

// appendSigned adds a number that can be negative to a slice.
//
// Parameters:
//   - dst: the slice.
//   - number: the number.
func appendSigned(dst []byte, number int64) []byte {
	if number > 0 {
		return appendNumber(dst, uint64(2*number-1))
	}
	return appendNumber(dst, uint64(-2*number))
}

// appendText adds a text to a slice.
//
// Parameters:
//   - dst: the slice.
//   - text: the text.
func appendText[T string | []byte](dst []byte, text T) []byte {
	return append(appendNumber(dst, uint64(len(text))), text...)
}

// appendValue adds a text with a name to a slice.
//
// Parameters:
//   - dst: the slice.
//   - name, text: the name and the text.
func appendValue(dst []byte, name, text string) []byte {
	return appendText(appendSigned(appendText(dst, name), -1), text)
}

// appendTime adds a time with its time base to a slice.
//
// Parameters:
//   - dst: the slice.
//   - base: the position of the time base in the list of the file.
//   - time: the time.
func (m *muxer) appendTime(dst []byte, base int, time int64) []byte {
	return appendNumber(dst, uint64(time)*uint64(len(m.bases))+uint64(base))
}

// writeHeader writes a header with its code, its length and its checksums.
//
// Parameters:
//   - code: the code.
//   - contents: the contents.
func (m *muxer) writeHeader(code uint64, contents []byte) {
	start := binary.BigEndian.AppendUint64(nil, code)
	size := len(contents) + 4
	start = appendNumber(start, uint64(size))
	if size > largeHeader {
		start = binary.BigEndian.AppendUint32(start, checksum(0, start))
	}
	w := m.out.Writer
	w.Write(start)
	w.Write(contents)
	w.Big32(checksum(0, contents))
}

// WriteHeader writes the start of the file and all headers.
func (m *muxer) WriteHeader() error {
	out := m.out
	out.Metadata.ToNative(metadataNames)
	for _, s := range out.Streams {
		s.Metadata.ToNative(metadataNames)
	}
	for _, c := range out.Chapters {
		c.Metadata.ToNative(metadataNames)
	}
	out.Writer.WriteString(marker)
	m.writeHeader(mainCode, m.mainHeader())
	for _, s := range out.Streams {
		header, err := m.streamHeader(s)
		if err != nil {
			return err
		}
		m.writeHeader(streamCode, header)
	}

	out.NormalizeCreationTime()
	values, count := appendMetadata(nil, &out.Metadata)
	m.writeInformation(0, []byte{0, 0, 0}, values, count)
	for _, s := range out.Streams {
		if values, count := streamValues(s); count > 0 {
			m.writeInformation(s.Index+1, []byte{0, 0, 0}, values, count)
		}
	}
	for i, c := range out.Chapters {
		values, count := appendMetadata(nil, &c.Metadata)
		place := m.appendTime(appendSigned(nil, int64(i)+1), m.chapters[i], c.Start)
		m.writeInformation(0, appendNumber(place, uint64(c.End-c.Start)), values, count)
	}
	return nil
}

// mainHeader returns the contents of the main header.
func (m *muxer) mainHeader() (h []byte) {
	h = appendNumber(h, uint64(m.version))
	if m.version > stableVersion {
		h = appendNumber(h, 1) // The minor version.
	}
	h = appendNumber(h, uint64(len(m.states)))
	h = appendNumber(h, uint64(m.maxDistance))
	h = appendNumber(h, uint64(len(m.bases)))
	for _, base := range m.bases {
		h = appendNumber(appendNumber(h, uint64(base.Num)), uint64(base.Den))
	}
	h = m.appendCodes(h)
	h = appendNumber(h, uint64(len(m.prefixes)-1))
	for _, prefix := range m.prefixes[1:] {
		h = appendText(h, prefix)
	}
	if m.version > stableVersion {
		h = appendNumber(h, uint64(m.mode))
	}
	return h
}

// appendCodes adds the table for the first byte of a frame to a slice. Each entry has a number of rows with consecutive
// sizes. Fields at the end of an entry are not necessary if they have the usual value.
//
// Parameters:
//   - dst: the slice.
func (m *muxer) appendCodes(dst []byte) []byte {
	previous := frameCode{multiple: 1}
	for i := 0; i < len(m.codes); {
		row, fields := m.codes[i], 0
		for field, changed := range [...]bool{
			row.delta != previous.delta, row.multiple != previous.multiple, row.stream != previous.stream, row.low != 0,
		} {
			if changed {
				fields = field + 1
			}
		}
		if row.prefix != previous.prefix {
			fields = 8
		}
		count := 0
		for ; i < len(m.codes); i++ {
			if i == 'N' {
				continue
			}
			expected := row
			if expected.low += uint16(count); int(row.low)+count > math.MaxUint16 || m.codes[i] != expected {
				break
			}
			count++
		}
		if count != int(row.multiple)-int(row.low) {
			fields = 6 // As in FFmpeg, also if the prefix changes. The prefix of the next entry is then different.
		}
		dst = appendNumber(dst, uint64(row.flags))
		dst = appendNumber(dst, uint64(fields))
		const noMatch = 1 - 1<<62
		for field, value := range [...][]byte{
			appendSigned(nil, int64(row.delta)), appendNumber(nil, uint64(row.multiple)), appendNumber(nil, uint64(row.stream)),
			appendNumber(nil, uint64(row.low)), {0}, appendNumber(nil, uint64(count)),
			appendNumber(nil, uint64(noMatch&math.MaxUint64)), {row.prefix},
		} {
			if field < fields {
				dst = append(dst, value...)
			}
		}
		previous = row
	}
	return dst
}

// streamHeader returns the contents of the header of a stream.
//
// Parameters:
//   - s: the stream.
func (m *muxer) streamHeader(s *avformat.Stream) (h []byte, err error) {
	if s.Tag == 0 {
		return nil, fmt.Errorf("nut: no codec tag defined for stream %d", s.Index)
	}
	kind := slices.Index(streamTypes[:], s.Type)
	if kind < 0 {
		kind = len(streamTypes) - 1
	}
	state := &m.states[s.Index]
	h = appendNumber(h, uint64(s.Index))
	h = appendNumber(h, uint64(kind))
	h = appendNumber(h, 4) // The length of the code.
	h = binary.LittleEndian.AppendUint32(h, s.Tag)
	h = appendNumber(h, uint64(state.base))
	h = appendNumber(h, uint64(state.shift))
	h = appendNumber(h, uint64(state.maxDistance))
	h = appendNumber(h, uint64(s.VideoDelay))
	h = append(h, 0) // The flags.
	h = appendText(h, s.Extradata)
	switch s.Type {
	case avcodec.Audio:
		h = appendNumber(h, uint64(s.SampleRate))
		h = appendNumber(h, 1) // The denominator of the sample rate.
		h = appendNumber(h, uint64(s.Layout.Channels))
	case avcodec.Video:
		h = appendNumber(h, uint64(s.Width))
		h = appendNumber(h, uint64(s.Height))
		aspect := s.Aspect
		if aspect.Num <= 0 || aspect.Den <= 0 {
			aspect = avutil.Rational{}
		}
		h = appendNumber(h, uint64(aspect.Num))
		h = appendNumber(h, uint64(aspect.Den))
		h = append(h, 0) // The color space is not known.
	}
	return h, nil
}

// writeInformation writes a header with metadata.
//
// Parameters:
//   - stream: the number of the stream plus one, or zero.
//   - place: the number, the start and the duration of the chapter, or 3 bytes with the value zero.
//   - values: the metadata.
//   - count: the number of values.
func (m *muxer) writeInformation(stream int, place, values []byte, count int) {
	h := append(appendNumber(nil, uint64(stream)), place...)
	m.writeHeader(infoCode, append(appendNumber(h, uint64(count)), values...))
}

// appendMetadata adds metadata to a slice. The second result is the number of values.
//
// Parameters:
//   - dst: the slice.
//   - metadata: the metadata.
func appendMetadata(dst []byte, metadata *avutil.Dict) ([]byte, int) {
	for key, text := range metadata.All() {
		dst = appendValue(dst, key, text)
	}
	return dst, metadata.Len()
}

// streamValues returns the metadata, the dispositions and the frame rate of a stream. The second result is the number of
// values.
//
// Parameters:
//   - s: the stream.
func streamValues(s *avformat.Stream) ([]byte, int) {
	values, count := appendMetadata(nil, &s.Metadata)
	for _, d := range dispositions {
		if s.Disposition&d.Value != 0 {
			values = appendValue(values, "Disposition", d.Name)
			count++
		}
	}
	if s.Type == avcodec.Video {
		rate := s.BaseRate
		if rate.Num <= 0 || rate.Den <= 0 {
			rate = s.AverageRate
		}
		values = appendValue(values, "r_frame_rate", rate.String())
		count++
	}
	return values, count
}

// neededFlags returns the properties that the header of a frame must have if the frame uses a row of the table.
//
// Parameters:
//   - row: the row.
//   - p: the packet.
//   - hasSide: true if the frame has side data.
func (m *muxer) neededFlags(row *frameCode, p *avcodec.Packet, hasSide bool) (flags int) {
	s := &m.states[p.Stream]
	distance := p.PTS - s.lastPTS
	prefix := m.prefixes[row.prefix]
	for _, c := range [...]struct {
		needed bool
		flag   int
	}{
		{p.Key, flagKey},
		{p.Stream != row.stream, flagStream},
		{len(p.Data) >= int(row.multiple), flagSize},
		{distance != int64(row.delta), flagCodedTime},
		{hasSide, flagSideData},
		{int64(len(p.Data)) > 2*m.maxDistance || max(distance, -distance) > s.maxDistance, flagChecksum},
		{len(prefix) > 0 && (len(p.Data) > largeHeader || !bytes.HasPrefix(p.Data, prefix)), flagPrefix},
	} {
		if c.needed {
			flags |= c.flag
		}
	}
	return flags | int(row.flags)&flagCoded
}

// bestPrefix returns the number of the longest prefix of a packet.
//
// Parameters:
//   - data: the data of the packet.
func (m *muxer) bestPrefix(data []byte) (best int) {
	if len(data) > largeHeader {
		return 0
	}
	for i, prefix := range m.prefixes {
		if len(prefix) > len(m.prefixes[best]) && bytes.HasPrefix(data, prefix) {
			best = i
		}
	}
	return best
}

// selectCode returns the row of the table that gives the shortest header.
//
// Parameters:
//   - p: the packet.
//   - size: the number of bytes with the side data.
//   - codedTime: the time in the header.
//   - prefix: the number of the best prefix.
//   - hasSide: true if the frame has side data.
func (m *muxer) selectCode(p *avcodec.Packet, size int, codedTime uint64, prefix int, hasSide bool) (best byte) {
	shortest := math.MaxInt
	for i := range m.codes {
		row := &m.codes[i]
		flags := int(row.flags)
		if flags&flagInvalid != 0 || row.multiple == 0 || size%int(row.multiple) != int(row.low) {
			continue
		}
		length, needed := 0, m.neededFlags(row, p, hasSide)
		if flags&flagCoded != 0 {
			length++
			flags = needed
		}
		if flags&needed != needed || (flags^needed)&flagKey != 0 {
			continue
		}
		if flags&flagStream != 0 {
			length += numberLength(uint64(p.Stream))
		}
		if flags&flagSize != 0 {
			length += numberLength(uint64(size / int(row.multiple)))
		}
		if flags&flagChecksum != 0 {
			length += 4
		}
		if flags&flagCodedTime != 0 {
			length += numberLength(codedTime)
		}
		usual := len(m.prefixes[row.prefix])
		if flags&flagCoded != 0 && len(m.prefixes[prefix]) > usual+1 {
			flags |= flagPrefix
		}
		if flags&flagPrefix != 0 {
			length += 1 - len(m.prefixes[prefix])
		} else {
			length -= usual
		}
		// If two headers have the same length, use the one with the fewest fields.
		length *= 4
		if flags&flagCodedTime == 0 {
			length++
		}
		if flags&flagChecksum == 0 {
			length++
		}
		if length < shortest {
			shortest, best = length, byte(i)
		}
	}
	return best
}

// WritePacket writes a frame, and a synchronization point if it is necessary.
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	if p.PTS < 0 {
		return fmt.Errorf("nut: stream %d: a frame has no time or the negative time %d; try the option -fflags genpts", p.Stream, p.PTS)
	}
	var side []byte
	hasSide := false
	if m.version > stableVersion {
		if list := p.AllSideData(); len(list) > 0 {
			hasSide = true
			var err error
			if side, err = m.sideData(list); err != nil {
				return err
			}
		}
	}
	w, s, size := m.out.Writer, &m.states[p.Stream], len(p.Data)+len(side)
	const longestHeader = 30
	needsPoint := !m.started || p.Key && s.lastFlags&flagKey == 0 || int64(size)+longestHeader+w.Tell() >= m.lastSync+m.maxDistance
	if needsPoint && (m.mode&syncNone == 0 || !m.started) {
		m.writePoint(p)
	}

	coded := p.PTS & (1<<s.shift - 1)
	if s.fullTime(coded) != p.PTS {
		coded = p.PTS + 1<<s.shift
	}
	best := m.bestPrefix(p.Data)
	code := m.selectCode(p, size, uint64(coded), best, hasSide)
	row := &m.codes[code]
	flags, prefix := int(row.flags), int(row.prefix)
	header := append(make([]byte, 0, longestHeader), code)
	if flags&flagCoded != 0 {
		needed := m.neededFlags(row, p, hasSide)
		header = appendNumber(header, uint64((flags^needed)&^flagCoded))
		flags = needed
	}
	if flags&flagStream != 0 {
		header = appendNumber(header, uint64(p.Stream))
	}
	if flags&flagCodedTime != 0 {
		header = appendNumber(header, uint64(coded))
	}
	if flags&flagSize != 0 {
		header = appendNumber(header, uint64(size/int(row.multiple)))
	}
	if flags&flagPrefix != 0 {
		prefix = best
		header = appendNumber(header, uint64(prefix))
	}
	if flags&flagChecksum != 0 {
		header = binary.BigEndian.AppendUint32(header, checksum(0, header))
	}
	w.Write(header)
	if flags&flagSideData != 0 {
		w.Write(side)
	}
	w.Write(p.Data[len(m.prefixes[prefix]):])

	s.lastFlags, s.lastPTS = flags, p.PTS
	m.addKeyFrame(p, flags)
	if m.lastBase < 0 || avutil.CompareTimes(m.last, m.bases[m.lastBase], p.PTS, m.bases[s.base]) < 0 {
		m.last, m.lastBase = p.PTS, s.base
	}
	return nil
}

// addKeyFrame adds a key frame to the index.
//
// Parameters:
//   - p: the packet.
//   - flags: the properties of the frame.
func (m *muxer) addKeyFrame(p *avcodec.Packet, flags int) {
	if flags&flagKey == 0 || m.mode&syncNone != 0 {
		return
	}
	m.out.Streams[p.Stream].AddEntry(avformat.IndexEntry{Position: m.lastSync, Time: p.PTS, Key: true})
	if count := len(m.points); count > 0 {
		times := &m.keyFrames[p.Stream]
		for len(*times) <= count {
			*times = append(*times, avutil.NoTimestamp)
		}
		if (*times)[count] == avutil.NoTimestamp {
			(*times)[count] = p.PTS
		}
	}
}

// writePoint writes a synchronization point.
//
// Parameters:
//   - p: the packet that follows.
func (m *muxer) writePoint(p *avcodec.Packet) {
	position := int64(math.MaxInt64) // All streams have a key frame after this position.
	state := &m.states[p.Stream]
	base := m.bases[state.base]
	m.resetTimes(base, p.DTS)
	for i, s := range m.out.Streams {
		to := m.bases[m.states[i].base]
		time := avutil.Rescale(p.DTS, int64(base.Num)*int64(to.Den), int64(base.Den)*int64(to.Num), avutil.RoundDown)
		if j := s.Entries.Search(time, avformat.SeekBackward); j >= 0 {
			position = min(position, s.Entries[j].Position)
			if !m.writeIndex && 2*j > len(s.Entries) {
				s.Entries = s.Entries[:copy(s.Entries, s.Entries[j:])] // The entries before this one are not necessary.
			}
		}
	}
	m.lastSync, m.started = m.out.Writer.Tell(), true
	header := m.appendTime(nil, state.base, p.DTS)
	distance := int64(0)
	if position != math.MaxInt64 {
		distance = (m.lastSync - position) >> 4
	}
	header = appendNumber(header, uint64(distance))
	if m.mode&syncTimestamped != 0 {
		header = m.appendTime(header, state.base, avutil.RescaleTime(time.Now().UnixMicro(), avutil.Microseconds, base))
	}
	m.writeHeader(syncCode, header)
	if m.writeIndex {
		m.points = append(m.points, m.lastSync)
	}
}

// WriteTrailer writes the index.
func (m *muxer) WriteTrailer() error {
	if len(m.points) == 0 || m.lastBase < 0 {
		return nil
	}
	x := m.appendTime(nil, m.lastBase, m.last)
	x = appendNumber(x, uint64(len(m.points)))
	previous := int64(0)
	for _, position := range m.points {
		x = appendNumber(x, uint64(position>>4-previous>>4))
		previous = position
	}
	for _, times := range m.keyFrames {
		x = m.appendKeyFrames(x, times)
	}
	size := len(x) + 12 // The distance to the start of the index and the checksum follow.
	distance := 8 + size + (bits.Len(uint(size))-1)/7 + 1
	if size > largeHeader {
		distance += 4
	}
	m.writeHeader(indexCode, binary.BigEndian.AppendUint64(x, uint64(distance)))
	return nil
}

// appendKeyFrames adds the part of the index for one stream to a slice.
//
// Parameters:
//   - dst: the slice.
//   - times: refer to the field keyFrames.
func (m *muxer) appendKeyFrames(dst []byte, times []int64) []byte {
	count, last := len(m.points), int64(-1)
	for len(times) < count {
		times = append(times, avutil.NoTimestamp)
	}
	for j := 0; j < count; j++ {
		if j > 0 && times[j] != avutil.NoTimestamp && times[j] == times[j-1] {
			m.out.Warn("Multiple keyframes with same PTS")
			times[j] = avutil.NoTimestamp
		}
		// An element is for a number of equal points and for the point after them.
		start, present := j, (times[j] != avutil.NoTimestamp) != (j+1 == count)
		for j < count && (times[j] != avutil.NoTimestamp) == present {
			j++
		}
		element := 1 + 4*uint64(j-start)
		if present {
			element += 2
		}
		dst = appendNumber(dst, element)
		for _, time := range times[start:min(j+1, count)] {
			if time != avutil.NoTimestamp {
				dst = appendNumber(dst, uint64(time-last))
				last = time
			}
		}
	}
	return dst
}

// errSideData is the error for side data with an incorrect size.
var errSideData = errors.New("nut: the side data of a packet is not correct")

// sideData returns the side data and the metadata of a packet in the form for the file.
//
// Parameters:
//   - list: the side data.
func (m *muxer) sideData(list avcodec.SideDataList) ([]byte, error) {
	var values, texts []byte
	valueCount, textCount := 0, 0
	// number adds an integer to the side data.
	number := func(name string, value uint32) {
		values = appendSigned(appendText(values, name), int64(value))
		valueCount++
	}
	// binaryValue adds bytes to the side data.
	binaryValue := func(name string, data []byte) {
		values = appendText(appendSigned(appendText(values, name), -2), "bin")
		values = appendText(values, data)
		valueCount++
	}
	order := binary.LittleEndian
	for _, side := range list {
		data := side.Data
		switch side.Type {
		case avcodec.SideMetadataUpdate, avcodec.SideStrings:
			if len(data) == 0 || data[len(data)-1] != 0 || bytes.Count(data, []byte{0})%2 != 0 {
				return nil, errSideData
			}
			fields := bytes.Split(data[:len(data)-1], []byte{0})
			for i := 0; i < len(fields); i += 2 {
				texts = appendValue(texts, string(fields[i]), string(fields[i+1]))
				textCount++
			}
		case avcodec.SidePalette:
			binaryValue("Palette", data)
		case avcodec.SideNewExtradata:
			binaryValue("Extradata", data)
		case avcodec.SideMatroskaBlockAdditional:
			if len(data) < 8 {
				return nil, errSideData
			}
			binaryValue(fmt.Sprintf(blockAdditionalName, int64(binary.BigEndian.Uint64(data))), data[8:])
		case avcodec.SideParameterChange:
			if len(data) < 16 {
				return nil, errSideData
			}
			flags := order.Uint32(data)
			if data = data[4:]; flags&changeSampleRate != 0 {
				number("SampleRate", order.Uint32(data))
				data = data[4:]
			}
			if flags&changeDimensions != 0 {
				number("Width", order.Uint32(data))
				number("Height", order.Uint32(data[4:]))
			}
		case avcodec.SideSkipSamples:
			if len(data) < 8 {
				return nil, errSideData
			}
			for i, name := range [...]string{"SkipStart", "SkipEnd"} {
				if samples := order.Uint32(data[4*i:]); samples != 0 {
					number(name, samples)
				}
			}
		case avcodec.SideQualityStats, avcodec.SideIAMFMixGain, avcodec.SideIAMFDemixing, avcodec.SideIAMFReconGain:
		default:
			vendor := "Lavf"
			if !m.out.BitExact {
				vendor = m.out.Vendor()
			}
			binaryValue(fmt.Sprintf("UserData%s-SD-%d", vendor, side.Type), data)
		}
	}
	values = append(appendNumber(nil, uint64(valueCount)), values...)
	return append(appendNumber(values, uint64(textCount)), texts...), nil
}
