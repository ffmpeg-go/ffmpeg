// NUT demuxer
// Copyright (c) 2004-2006 Michael Niedermayer
// Copyright (c) 2003 Alex Beregszaszi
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

// Ported to Go from libavformat/nutdec.c in FFmpeg 9.1.

package nut

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "nut", LongName: "NUT", Extensions: []string{"nut"}},
		SeekToPTS:  true, Probe: probe, Open: open,
	})
}

// demuxer reads a NUT file.
type demuxer struct {
	container
	in         *avformat.Input
	next       uint64 // The code of the next header if the demuxer read the code but not the header.
	lastResync int64  // The position of the last search for a header after an error.
	points     []syncPoint
	readers    []readerState
	opened     bool // The demuxer read all headers at the start of the file.
}

// readerState is the part of a stream that only the demuxer needs.
type readerState struct {
	known   bool  // The demuxer read the header.
	skip    bool  // Discard the frames before the next key frame.
	highest int64 // The highest time of a frame.
}

// damaged returns the error for a file that is not correct.
//
// Parameters:
//   - format, values: the message, as in [fmt.Sprintf].
func damaged(format string, values ...any) error {
	return fmt.Errorf("nut: "+format+": %w", append(values, avutil.ErrInvalidData)...)
}

// probe examines the start of a file. Refer to [avformat.DemuxerDescriptor].
func probe(start []byte) int {
	if strings.Contains(string(start), string(binary.BigEndian.AppendUint64(nil, mainCode))) {
		return avformat.ProbeScoreMax
	}
	return 0
}

// readNumber reads a number that has 7 bits in each byte. The highest bits come first.
//
// Parameters:
//   - r: the reader.
func readNumber(r *avformat.Reader) (number uint64) {
	for {
		b := r.Byte()
		number = number<<7 | uint64(b&0x7F)
		if b&0x80 == 0 {
			return number
		}
	}
}

// readSigned reads a number that can be negative.
//
// Parameters:
//   - r: the reader.
func readSigned(r *avformat.Reader) int64 {
	number := int64(readNumber(r) + 1)
	if number&1 != 0 {
		return -(number >> 1)
	}
	return number >> 1
}

// These are the limits for the length of a text.
const (
	maxName  = 255
	maxValue = 1023
)

// readText reads a text.
//
// Parameters:
//   - r: the reader.
//   - most: the largest number of bytes. The function skips a longer text and returns an error.
func readText(r *avformat.Reader, most int) (string, error) {
	length := readNumber(r)
	if length > uint64(most) {
		_ = r.Skip(int64(min(length, math.MaxInt32)))
		return "", damaged("a text is too long")
	}
	data := make([]byte, length)
	if r.Read(data) < len(data) {
		return "", io.ErrUnexpectedEOF
	}
	text, _, _ := strings.Cut(string(data), "\x00")
	return text, nil
}

// readHeader reads the length and the contents of a header, and examines the checksums. The result is a reader for the
// contents with the 4 bytes of the checksum.
//
// Parameters:
//   - code: the code before the header.
func (d *demuxer) readHeader(code uint64) (*avformat.Reader, error) {
	size, err := d.readLength(code)
	if err != nil {
		return nil, err
	}
	data, err := d.in.Reader.Bytes(size)
	if err != nil {
		return nil, err
	}
	if len(data) < 4 || checksum(0, data) != 0 {
		return nil, damaged("the checksum of a header is not correct")
	}
	return avformat.NewMemoryReader(data), nil
}

// readLength reads the length of a header.
//
// Parameters:
//   - code: the code before the header.
func (d *demuxer) readLength(code uint64) (size int64, err error) {
	r := d.in.Reader
	start := binary.BigEndian.AppendUint64(nil, code)
	for more := true; more; {
		b := r.Byte()
		start = append(start, b)
		size = size<<7 | int64(b&0x7F)
		if more = b&0x80 != 0; size > math.MaxInt32 || len(start) > 20 {
			return 0, damaged("the length of a header is not correct")
		}
	}
	if size > largeHeader {
		start = binary.BigEndian.AppendUint32(start, r.Big32())
		if checksum(0, start) != 0 {
			return 0, damaged("the checksum of a length is not correct")
		}
	}
	return size, nil
}

// findCode finds the next header.
//
// Parameters:
//   - position: the position at which the search starts, or a negative number for the current position.
//
// The result is the code of the header, or zero if there is no header. The reader is then after the code.
func (d *demuxer) findCode(position int64) uint64 {
	r := d.in.Reader
	if position >= 0 {
		// This can fail if the input is a pipe. Then the search starts at the current position.
		_ = r.SeekTo(position)
	}
	for code := uint64(0); !r.EOF(); {
		code = code<<8 | uint64(r.Byte())
		if code>>56 != 'N' {
			continue
		}
		switch code {
		case mainCode, streamCode, syncCode, indexCode, infoCode:
			return code
		}
	}
	return 0
}

// find finds the next header with a given code.
//
// Parameters:
//   - code: the code.
//   - position: refer to findCode.
//
// The result is the position of the code, or -1.
func (d *demuxer) find(code uint64, position int64) int64 {
	for {
		switch d.findCode(position) {
		case code:
			return d.in.Reader.Tell() - 8
		case 0:
			return -1
		}
		position = -1
	}
}

// open reads all headers before the first frame, and the index at the end of the file.
//
// Parameters:
//   - in: the input.
//   - options: the private options. There are none.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{in: in}
	r := in.Reader
	for position := int64(0); ; {
		at := d.find(mainCode, position)
		if at < 0 {
			return nil, damaged("no main startcode found")
		}
		err := d.readMainHeader()
		if err == nil {
			break
		}
		in.Warn(err.Error())
		position = at + 1
	}
	for position, known := int64(0), 0; known < len(d.states); {
		at := d.find(streamCode, position)
		if at < 0 {
			return nil, damaged("not all stream headers found")
		}
		if err := d.readStreamHeader(); err != nil {
			in.Warn(err.Error())
		} else {
			known++
		}
		position = at + 1
	}
	for position := int64(0); d.next != syncCode; position = r.Tell() {
		switch d.next = d.findCode(position); d.next {
		case 0:
			return nil, damaged("EOF before video frames")
		case infoCode:
			if err := d.readInformation(); err != nil {
				in.Warn(err.Error())
			}
		}
	}
	start := r.Tell()
	in.SetDataStart(start - 8)
	if r.Seekable() {
		if err := d.readIndex(); err != nil {
			in.Warn(err.Error())
		}
		if err := r.SeekTo(start); err != nil {
			return nil, err
		}
	}
	in.Metadata.ToGeneric(metadataNames)
	for _, s := range in.Streams {
		s.Metadata.ToGeneric(metadataNames)
	}
	for _, c := range in.Chapters {
		c.Metadata.ToGeneric(metadataNames)
	}
	d.opened = true
	return d, nil
}

// readMainHeader reads the main header and adds the streams.
func (d *demuxer) readMainHeader() error {
	r, err := d.readHeader(mainCode)
	if err != nil {
		return err
	}
	var c container
	version := readNumber(r)
	if version < minVersion || version > maxVersion {
		return fmt.Errorf("nut: version %d: %w", version, avutil.ErrUnsupported)
	}
	if c.version = int(version); c.version > stableVersion {
		readNumber(r) // The minor version.
	}
	streams := readNumber(r)
	if streams == 0 || streams > uint64(d.in.StreamLimit()) {
		return damaged("the number of streams %d is not correct", streams)
	}
	const largestDistance = 65536
	c.maxDistance = int64(min(uint64(uint32(readNumber(r))), largestDistance))
	bases := readNumber(r)
	if bases == 0 || bases >= uint64(r.Size())/2 {
		return damaged("the number of time bases %d is not correct", bases)
	}
	for range bases {
		num, den := readNumber(r), readNumber(r)
		if num == 0 || den == 0 || num > math.MaxInt32 || den > math.MaxInt32 || avutil.GCD(int64(num), int64(den)) != 1 {
			return damaged("the time base %d/%d is not correct", num, den)
		}
		c.bases = append(c.bases, avutil.Rational{Num: int(num), Den: int(den)})
	}
	if err := c.readFrameCodes(r, int(streams)); err != nil {
		return err
	}
	if err := c.readPrefixes(r); err != nil {
		return err
	}
	if c.version > stableVersion && r.Size()-r.Tell() > 4 {
		c.mode = syncMode(readNumber(r))
	}
	if r.EOF() {
		return damaged("the main header is too short")
	}
	c.states = make([]streamState, streams)
	d.container, d.readers = c, make([]readerState, streams)
	for i := range d.readers {
		d.readers[i].highest = avutil.NoTimestamp
		d.in.AddStream(avcodec.Parameters{}, avutil.Rational{Num: 1, Den: 90000})
	}
	return nil
}

// readFrameCodes reads the table for the first byte of a frame.
//
// Parameters:
//   - r: the reader for the main header.
//   - streams: the number of streams.
func (c *container) readFrameCodes(r *avformat.Reader, streams int) error {
	const reservedCode = 'N' // The codes of the headers start with this letter.
	// number reads a number that has a maximum of 31 bits.
	number := func() int { return int(int32(readNumber(r))) }
	row := frameCode{multiple: 1}
	for i := 0; i < len(c.codes); {
		row.flags = uint16(readNumber(r))
		fields := number()
		if fields < 0 {
			return damaged("the number of fields %d is not correct", fields)
		}
		multiple, size := int(row.multiple), 0
		row.reserved = 0
		if fields > 0 {
			row.delta = int16(readSigned(r))
		}
		if fields > 1 {
			multiple = number()
			row.multiple = uint16(multiple)
		}
		if fields > 2 {
			row.stream = number()
		}
		if fields > 3 {
			size = number()
		}
		if fields > 4 {
			row.reserved = uint8(readNumber(r))
		}
		count := multiple - size
		if fields > 5 {
			count = number()
		}
		if fields > 6 {
			readSigned(r)
		}
		if fields > 7 {
			row.prefix = uint8(readNumber(r))
		}
		for range fields - 8 {
			if r.EOF() {
				return damaged("the main header is too short")
			}
			readNumber(r)
		}

		free := len(c.codes) - i
		if i <= reservedCode {
			free--
		}
		if count <= 0 || count > free {
			return damaged("the number of rows %d at %d is not correct", count, i)
		}
		if row.stream < 0 || row.stream >= streams {
			return damaged("the stream number %d is not correct", row.stream)
		}
		if size < 0 || size > math.MaxInt32-count {
			return damaged("the size of a frame is not correct")
		}
		for j := 0; j < count; i++ {
			if i == reservedCode {
				c.codes[i].flags = flagInvalid
				continue
			}
			row.low = uint16(size + j)
			c.codes[i] = row
			j++
		}
	}
	c.codes[reservedCode].flags = flagInvalid
	return nil
}

// readPrefixes reads the bytes that are not in the frames, because many frames start with them.
//
// Parameters:
//   - r: the reader for the main header.
func (c *container) readPrefixes(r *avformat.Reader) error {
	c.prefixes = [][]byte{nil}
	if r.Size()-r.Tell() <= 4 {
		return nil
	}
	count, left := readNumber(r), uint64(1024)
	if count > 127 {
		return damaged("the number of prefixes %d is not correct", count)
	}
	for range count {
		size := readNumber(r)
		if size == 0 || size > 255 || size > left {
			return damaged("the size %d of a prefix is not correct", size)
		}
		left -= size
		prefix, err := r.Bytes(int64(size))
		if err != nil {
			return err
		}
		c.prefixes = append(c.prefixes, prefix)
	}
	return nil
}

// codecFor returns the codec for a code.
//
// Parameters:
//   - t: the type of the stream.
//   - tag: the code.
func codecFor(t avcodec.MediaType, tag uint32) avcodec.ID {
	switch t {
	case avcodec.Video:
		return avformat.TagTables{videoTags, riff.VideoTags, isom.VideoTags}.Codec(tag)
	case avcodec.Audio:
		return avformat.TagTables{audioTags, riff.AudioTags, otherAudioTags}.Codec(tag)
	case avcodec.Subtitle:
		return avformat.CodecFor(subtitleTags, tag)
	}
	return avformat.CodecFor(dataTags, tag)
}

// readStreamHeader reads the header of one stream.
func (d *demuxer) readStreamHeader() error {
	r, err := d.readHeader(streamCode)
	if err != nil {
		return err
	}
	index := readNumber(r)
	if index >= uint64(len(d.states)) || d.readers[index].known {
		return damaged("the stream number %d is not correct", index)
	}
	s, state := d.in.Streams[index], streamState{}
	kind := readNumber(r)
	if kind >= uint64(len(streamTypes)) {
		return fmt.Errorf("nut: stream class %d: %w", kind, avutil.ErrUnsupported)
	}
	p := avcodec.Parameters{Type: streamTypes[kind]}
	switch size := readNumber(r); size {
	case 2:
		p.Tag = uint32(r.Uint16(binary.LittleEndian))
	case 4:
		p.Tag = r.Uint32(binary.LittleEndian)
	default:
		p.Tag = math.MaxUint32
	}
	if p.ID = codecFor(p.Type, p.Tag); p.ID == avcodec.None && p.Type != avcodec.Data {
		d.in.Warn(fmt.Sprintf("Unknown codec tag '0x%04x' for stream number %d", p.Tag, index))
	}
	base, shift := readNumber(r), readNumber(r)
	state.maxDistance = int64(int32(readNumber(r)))
	delay := readNumber(r)
	if base >= uint64(len(d.bases)) || shift >= 16 || delay >= 1000 {
		return damaged("the times of stream %d are not correct", index)
	}
	state.base, state.shift, p.VideoDelay = int(base), int(shift), int(delay)
	readNumber(r) // The flags of the stream.
	if size := readNumber(r); size > 0 {
		if p.Extradata, err = r.Bytes(int64(min(size, math.MaxInt64))); err != nil {
			return err
		}
	}

	var aspect avutil.Rational
	switch p.Type {
	case avcodec.Video:
		p.Width, p.Height = int(int32(readNumber(r))), int(int32(readNumber(r)))
		aspect = avutil.Rational{Num: int(int32(readNumber(r))), Den: int(int32(readNumber(r)))}
		if p.Width <= 0 || p.Height <= 0 || (aspect.Num == 0) != (aspect.Den == 0) {
			return damaged("the size of the video is not correct")
		}
		readNumber(r) // The color space.
	case avcodec.Audio:
		p.SampleRate = int(int32(readNumber(r)))
		readNumber(r) // The denominator of the sample rate.
		p.Layout.Channels = int(int32(readNumber(r)))
		if p.SampleRate <= 0 || p.Layout.Channels <= 0 {
			return damaged("the format of the audio is not correct")
		}
	}
	if r.EOF() {
		return damaged("the header of stream %d is too short", index)
	}
	s.Parameters, s.Aspect = p, aspect
	s.SetTimeBase(63, int64(d.bases[base].Num), int64(d.bases[base].Den))
	d.states[index], d.readers[index].known = state, true
	return nil
}

// value is one value of the metadata or of the side data.
type value struct {
	name   string
	kind   string // For example "UTF-8" for a text, "v" for an integer, or a name that the file gives.
	text   string
	number int64
	isData bool // The bytes of the value follow.
}

// readValue reads the name of a value and the value.
//
// Parameters:
//   - r: the reader.
func readValue(r *avformat.Reader) (v value, err error) {
	if v.name, err = readText(r, maxName); err != nil {
		return v, err
	}
	switch v.number = readSigned(r); {
	case v.number == -1:
		v.kind = "UTF-8"
		v.text, err = readText(r, maxValue)
	case v.number == -2:
		v.isData = true
		v.kind, err = readText(r, maxName)
	case v.number == -3:
		v.kind, v.number = "s", readSigned(r)
	case v.number == -4:
		v.kind, v.number = "t", int64(readNumber(r))
	case v.number < -4:
		v.kind = "r"
		readSigned(r)
	default:
		v.kind = "v"
	}
	return v, err
}

// readInformation reads the metadata of the file, of a stream or of a chapter.
func (d *demuxer) readInformation() error {
	r, err := d.readHeader(infoCode)
	if err != nil {
		return err
	}
	stream := readNumber(r) // The number of the stream plus one, or zero.
	if stream > uint64(len(d.in.Streams)) {
		return damaged("the stream number %d is not correct", stream)
	}
	code := readSigned(r)
	start, length, count := readNumber(r), readNumber(r), uint32(readNumber(r))
	metadata, updated := &d.in.Metadata, &d.in.MetadataUpdated
	var s *avformat.Stream
	switch {
	case stream > 0:
		s = d.in.Streams[stream-1]
		metadata, updated = &s.Metadata, &s.MetadataUpdated
	case code != 0:
		first, base := d.splitTime(start)
		c := d.in.AddChapter(code, base, first, int64(uint64(first)+length), "")
		if c == nil {
			return damaged("could not create chapter")
		}
		metadata, updated = &c.Metadata, new(bool)
	}
	for range count {
		v, err := readValue(r)
		if err != nil {
			return err
		}
		if v.isData {
			if v.text, err = readText(r, maxValue); err != nil {
				return err
			}
		}
		if v.kind != "UTF-8" {
			continue
		}
		switch {
		case code == 0 && v.name == "Disposition":
			d.setDisposition(v.text, s)
			continue
		case s != nil && v.name == "r_frame_rate":
			s.BaseRate = parseRate(v.text)
			continue
		}
		switch strings.ToLower(v.name) {
		case "uses", "depends", "replaces":
		default:
			metadata.Set(v.name, v.text)
			*updated = *updated || d.opened
		}
	}
	return nil
}

// splitTime separates a number that contains a time and its time base.
//
// Parameters:
//   - number: the number.
func (d *demuxer) splitTime(number uint64) (int64, avutil.Rational) {
	count := uint64(len(d.bases))
	return int64(number / count), d.bases[number%count]
}

// parseRate reads a frame rate, such as "25/1". The result is zero if the rate is not correct.
//
// Parameters:
//   - text: the text.
func parseRate(text string) (rate avutil.Rational) {
	_, _ = fmt.Sscanf(text, "%d/%d", &rate.Num, &rate.Den)
	if rate.Num >= 1000*rate.Den || rate.Num < 0 || rate.Den < 0 || rate.Num > math.MaxInt32 || rate.Den > math.MaxInt32 {
		return avutil.Rational{}
	}
	return rate
}

// setDisposition adds a disposition to one stream or to all streams.
//
// Parameters:
//   - name: the name of the disposition.
//   - s: the stream, or nil for all streams.
func (d *demuxer) setDisposition(name string, s *avformat.Stream) {
	i := slices.IndexFunc(dispositions, func(n avformat.DispositionName) bool { return n.Name == name })
	if i < 0 {
		d.in.Warn("unknown disposition type '" + name + "'")
		return
	}
	for _, other := range d.in.Streams {
		if s == nil || s == other {
			other.Disposition |= dispositions[i].Value
		}
	}
}

// readSyncPoint reads a synchronization point. It sets the times of all streams.
func (d *demuxer) readSyncPoint() (point syncPoint, err error) {
	d.lastSync = d.in.Reader.Tell() - 8
	point.position = d.lastSync
	r, err := d.readHeader(syncCode)
	if err != nil {
		return point, err
	}
	time, base := d.splitTime(readNumber(r))
	distance := readNumber(r)
	if d.mode&syncTimestamped != 0 {
		readNumber(r) // The date.
	}
	if r.EOF() || distance > uint64(point.position)/16 {
		return point, damaged("a synchronization point is not correct")
	}
	point.back = point.position - int64(16*distance)
	point.time = int64(float64(time) * base.Float() * 1e6)
	d.resetTimes(base, time)
	d.addPoint(point)
	return point, nil
}

// readFrameHeader reads the header of a frame.
//
// Parameters:
//   - code: the first byte of the frame.
//
// The result size is the number of bytes in the file after the header.
func (d *demuxer) readFrameHeader(code byte) (size int64, stream int, pts int64, prefix []byte, err error) {
	r, row := d.in.Reader, &d.codes[code]
	if d.mode&syncNone == 0 && r.Tell() > d.lastSync+d.maxDistance {
		return 0, 0, 0, nil, damaged("the last frame was damaged")
	}
	flags := int(row.flags)
	if flags&flagInvalid != 0 {
		return 0, 0, 0, nil, damaged("the code %d of a frame is not correct", code)
	}
	if flags&flagCoded != 0 {
		flags ^= int(readNumber(r))
	}
	stream = row.stream
	if flags&flagStream != 0 {
		number := readNumber(r)
		if number >= uint64(len(d.states)) {
			return 0, 0, 0, nil, damaged("the stream number %d is not correct", number)
		}
		stream = int(number)
	}
	s := &d.states[stream]
	pts = s.lastPTS + int64(row.delta)
	if flags&flagCodedTime != 0 {
		if pts = int64(readNumber(r)); pts < 1<<s.shift {
			pts = s.fullTime(pts)
		} else {
			pts -= 1 << s.shift
		}
	}
	size = int64(row.low)
	if flags&flagSize != 0 {
		size += int64(row.multiple) * int64(min(readNumber(r), math.MaxInt32))
	}
	if flags&flagMatchTime != 0 {
		readSigned(r)
	}
	number := uint64(row.prefix)
	if flags&flagPrefix != 0 {
		number = readNumber(r)
	}
	reserved := uint64(row.reserved)
	if flags&flagReserved != 0 {
		reserved = readNumber(r)
	}
	for range reserved {
		if r.EOF() {
			return 0, 0, 0, nil, io.ErrUnexpectedEOF
		}
		readNumber(r)
	}
	if number >= uint64(len(d.prefixes)) {
		return 0, 0, 0, nil, damaged("the number %d of a prefix is not correct", number)
	}
	if size <= largeHeader {
		prefix = d.prefixes[number]
		size -= int64(len(prefix))
	}
	if flags&flagChecksum != 0 {
		r.Big32()
	} else if d.mode&syncNone == 0 && size > 2*d.maxDistance || max(s.lastPTS-pts, pts-s.lastPTS) > s.maxDistance {
		return 0, 0, 0, nil, damaged("frame size > 2max_distance and no checksum")
	}
	if size < 0 || size > math.MaxInt32 {
		return 0, 0, 0, nil, damaged("the size of a frame is not correct")
	}
	s.lastPTS, s.lastFlags = pts, flags
	return size, stream, pts, prefix, nil
}

// discards tells if the program does not need a frame.
//
// Parameters:
//   - stream: the number of the stream.
//   - pts: the time of the frame.
//   - key: true for a key frame.
func (d *demuxer) discards(stream int, pts int64, key bool) bool {
	r, level := &d.readers[stream], d.in.Streams[stream].Discard
	r.skip = r.skip && !key
	reordered := r.highest != avutil.NoTimestamp && r.highest > pts
	if !reordered {
		r.highest = pts
	}
	return r.skip || level >= avcodec.DiscardAll || level >= avcodec.DiscardNonKey && !key ||
		level >= avcodec.DiscardBidirectional && reordered
}

// readFrame reads a frame.
//
// Parameters:
//   - p: the packet.
//   - code: the first byte of the frame.
//
// The result is false if the program does not need the frame.
func (d *demuxer) readFrame(p *avcodec.Packet, code byte) (bool, error) {
	r := d.in.Reader
	size, stream, pts, prefix, err := d.readFrameHeader(code)
	if err != nil {
		return false, err
	}
	flags := d.states[stream].lastFlags
	key := flags&flagKey != 0
	if d.discards(stream, pts, key) {
		return false, r.Skip(size)
	}
	position := r.Tell()
	if flags&flagSideData != 0 {
		for range 2 { // The side data and the metadata have the same structure.
			if err := d.readSideData(p, position+size); err != nil {
				return false, err
			}
		}
		size -= r.Tell() - position
	}
	if len(prefix) == 0 {
		err = r.ReadPacket(p, int(size))
		p.Corrupt = false
	} else {
		p.Allocate(len(prefix) + int(size))
		got := r.Read(p.Data[copy(p.Data, prefix):])
		if p.Data = p.Data[:len(prefix)+got]; got == 0 && size > 0 {
			err = io.EOF
		}
	}
	if err != nil {
		return false, err
	}
	p.Stream, p.PTS, p.Key, p.Position = stream, pts, key, position
	return true, nil
}

// readSideData reads a list of values before the data of a frame.
//
// Parameters:
//   - p: the packet.
//   - end: the position after the frame.
func (d *demuxer) readSideData(p *avcodec.Packet, end int64) error {
	r := d.in.Reader
	var rate, width, height uint32
	for range uint32(readNumber(r)) {
		if r.Tell() >= end {
			return damaged("the side data is too long")
		}
		v, err := readValue(r)
		if err != nil {
			return err
		}
		switch {
		case v.isData:
			if err := d.readBinary(p, v.name, end); err != nil {
				return err
			}
		case v.kind != "v":
		case v.name == "SkipStart":
			p.SkipStart = int(int32(v.number))
		case v.name == "SkipEnd":
			p.SkipEnd = int(int32(v.number))
		case v.name == "SampleRate":
			rate = uint32(v.number)
		case v.name == "Width":
			width = uint32(v.number)
		case v.name == "Height":
			height = uint32(v.number)
		}
	}
	if r.Tell() >= end {
		return damaged("the side data is too long")
	}
	if rate != 0 || width|height != 0 {
		p.SideData.Set(avcodec.SideParameterChange, packChange(rate, width, height))
	}
	return nil
}

// These flags are at the start of the side data for a change of the parameters.
const (
	changeSampleRate = 4
	changeDimensions = 8
)

// packChange returns the side data for a change of the parameters.
//
// Parameters:
//   - rate: the new sample rate, or zero.
//   - width, height: the new size of the video, or zero.
func packChange(rate, width, height uint32) []byte {
	const size = 16
	data := make([]byte, 4, size)
	order := binary.LittleEndian
	flags := uint32(0)
	if rate != 0 {
		flags |= changeSampleRate
		data = order.AppendUint32(data, rate)
	}
	if width|height != 0 {
		flags |= changeDimensions
		data = order.AppendUint32(order.AppendUint32(data, width), height)
	}
	order.PutUint32(data, flags)
	return data[:size]
}

// readBinary reads side data that is not a number or a text.
//
// Parameters:
//   - p: the packet.
//   - name: the name of the side data.
//   - end: the position after the frame.
func (d *demuxer) readBinary(p *avcodec.Packet, name string, end int64) error {
	r := d.in.Reader
	size := readNumber(r)
	if left := end - r.Tell(); left <= 0 || size >= uint64(left) {
		return damaged("the side data is too long")
	}
	data, err := r.Bytes(int64(size))
	if err != nil {
		return err
	}
	var number int64
	if name == "Palette" {
		p.SideData.Set(avcodec.SidePalette, data)
	} else if name == "Extradata" {
		p.SideData.Set(avcodec.SideNewExtradata, data)
	} else if n, _ := fmt.Sscanf(name, blockAdditionalName, &number); n == 1 {
		p.SideData.Set(avcodec.SideMatroskaBlockAdditional, append(binary.BigEndian.AppendUint64(nil, uint64(number)), data...))
	} else if name != "ChannelLayout" {
		d.in.Warn("Unknown data " + name)
	}
	return nil
}

// blockAdditionalName is the name of the side data from the BlockAdditional elements of Matroska.
const blockAdditionalName = "CodecSpecificSide%d"

// ReadPacket reads the next packet. After an error, it continues at the next synchronization point.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	for {
		code, first := d.next, byte(0)
		if d.next = 0; code == 0 {
			first = r.Byte()
			if r.EOF() {
				return io.EOF
			}
			if first == 'N' {
				code = uint64(first)
				for range 7 {
					code = code<<8 | uint64(r.Byte())
				}
			}
		}
		found, err := false, error(nil)
		switch code {
		case mainCode, streamCode, indexCode:
			var size int64
			if size, err = d.readLength(code); err == nil {
				_ = r.Skip(size) // The end of the file can be there.
			}
		case infoCode:
			err = d.readInformation()
		case syncCode:
			if _, err = d.readSyncPoint(); err != nil {
				break
			}
			first = r.Byte()
			fallthrough
		case 0:
			found, err = d.readFrame(p, first)
		default:
			err = damaged("the code %#x is not correct", code)
		}
		if found {
			return nil
		}
		if err != nil {
			p.Release()
			*p = avcodec.Packet{PTS: avutil.NoTimestamp, DTS: avutil.NoTimestamp, Position: -1}
			d.next = d.findCode(max(d.lastSync, d.lastResync) + 1)
			if d.lastResync = r.Tell(); d.next == 0 {
				return damaged("there are no more synchronization points")
			}
		}
	}
}
