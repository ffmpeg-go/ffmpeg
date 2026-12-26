// The formats of security cameras and digital cameras
// Copyright (C) 2018 Paul B Mahol
// Copyright (c) 2020 Paul B Mahol
// Copyright (c) 2005 Ivo van Poorten
// Copyright (c) 2008 Ivo van Poorten
// Copyright (c) 2010 Anatoly Nenashev
// Copyright (c) 2012 Paul B Mahol
// Copyright (c) 2013 Peter Ross <pross@xvid.org>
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

// Ported to Go from libavformat/dhav.c, luodatdec.c, lmlm4.c, mxg.c, lvfdec.c, and cinedec.c in FFmpeg 9.1.

package oldvideo

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "dhav", LongName: "Video DAV", Extensions: []string{"dav"}},
		GenericIndex: true, NoByteSeek: true, Discontinuous: true, SeekToPTS: true,
	}, func(start audiofile.Head) int {
		if start.Has(0, "DAHUA") || start.Has(0, "DHAV") && len(start) > 4 && bytes.IndexByte([]byte{0xF0, 0xF1, 0xFC, 0xFD}, start[4]) >= 0 {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openDahua)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "luodat", LongName: "Video CCTV DAT", Extensions: []string{"dat"}}, GenericIndex: true,
	}, func(start audiofile.Head) int {
		if len(start) >= 0x2080 && start.Has(0, "luo ") && start.Has(0x1FFC, " oulliu ") && start.Number(little, 0x2004) != 0 &&
			start.Has(0x207C, " uil") {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openLuo)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "lmlm4", LongName: "raw lmlm4"},
	}, probeLinux4, openLinux4)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mxg", LongName: "MxPEG clip", Extensions: []string{"mxg"}},
	}, nil, openMxPEG)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "lvf", LongName: "LVF", Extensions: []string{"lvf"}}, GenericIndex: true,
	}, func(start audiofile.Head) int {
		const mostStreams = 256
		if !start.Has(0, "LVFF") {
			return 0
		}
		if streams := start.Number(little, 16); streams == 0 || streams > mostStreams {
			return avformat.ProbeScoreMax / 8
		}
		return avformat.ProbeScoreExtension
	}, openLVF)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "cine", LongName: "Phantom Cine"},
	}, func(start audiofile.Head) int {
		const leastHeader = 0x2C
		header := uint32(start.Half(little, 2))
		if start.Has(0, "CI") && header >= leastHeader && start.Half(little, 4) <= cineBayer && start.Half(little, 6) <= 1 &&
			start.Number(little, 20) != 0 && start.Number(little, 24) >= header && start.Number(little, 28) >= header &&
			start.Number(little, 32) >= header {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openCine)
}

// These are the types of the parts in the files of Dahua.
const (
	dahuaAudio    = 0xF0
	dahuaIgnored  = 0xF1
	dahuaPicture  = 0xFC // It is not a key frame.
	dahuaKeyFrame = 0xFD
)

var (
	dahuaVideo = map[byte]avcodec.ID{1: "mpeg4", 2: "h264", 3: "mjpeg", 4: "h264", 8: "h264", 12: "hevc"}
	dahuaSound = map[byte]avcodec.ID{
		0x07: "pcm_s8", 0x0C: pcm16, 0x10: pcm16, 0x0A: "pcm_mulaw", 0x16: "pcm_mulaw", 0x0E: "pcm_alaw", 0x1A: "aac", 0x1F: "mp2",
		0x21: "mp3", 0x0D: "adpcm_ms",
	}
	dahuaRates = [...]int{8000, 4000, 8000, 11025, 16000, 20000, 22050, 32000, 44100, 48000, 96000, 192000, 64000}
)

// dahuaTimes calculates the times of a stream. The file contains the date in seconds, and a counter of milliseconds.
type dahuaTimes struct {
	stream *avformat.Stream // Nil before the first packet.
	time   int64
	date   int64 // The date of the last packet in seconds, or none.
	count  int
	number int64
}

// dahua reads the DAV files of Dahua cameras.
type dahua struct {
	*file
	kind                  byte   // The type of the part. This and the subsequent fields are from the last part.
	number                uint32 // The number of the frame.
	date                  uint32
	count                 int // The counter of milliseconds.
	position              int64
	width, height, rate   int
	videoCodec, audioCode byte
	channels, sampleRate  int
	duration              int64
	video, audio          dahuaTimes
}

func openDahua(f *file) error {
	const header = 0x400
	d := &dahua{file: f}
	f.read, f.seek = d.readPacket, d.seekEntry
	f.Keep(5)
	mark, err := f.exact(5)
	if err != nil {
		return err
	}
	switch {
	case string(mark) == "DAHUA":
		f.Skip(header - 5)
	case string(mark[:4]) == "DHAV":
		f.Skip(-5)
	case f.Seekable():
		// Each part has its size at the end. Go back from the end of the file to the first part.
		start := int64(0)
		f.SeekTo(f.Size() - 8)
		for f.Tag() == "dhav" {
			size := int64(f.int32()) + 8
			if size < 9 {
				break
			}
			start = f.Tell()
			if err := f.Skip(-size); err != nil {
				return err
			}
		}
		f.SeekTo(start)
	}
	d.duration = d.findDuration()
	f.in.NoHeader = true
	return nil
}

// dahuaDate converts a date to seconds.
//
// Parameters:
//   - date: the date, with some bits for each unit.
func dahuaDate(date uint32) int64 {
	field := func(shift, bits int) int64 { return int64(date >> shift & (1<<bits - 1)) }
	year, month := field(26, 6)+2000, field(22, 4)
	if month < 3 { // The year of this calculation starts in March, so that a leap day is the last day.
		month += 12
		year--
	}
	days := field(17, 5) + (153*month-457)/5 + 365*year + year/4 - year/100 + year/400 - 719469
	return 86400*days + 3600*field(12, 5) + 60*field(6, 6) + field(0, 6)
}

// findDuration returns the difference between the dates of the first part and of the last part in milliseconds. The result is
// zero if it is not known.
func (d *dahua) findDuration() int64 {
	const least, dateAt, mostEnd = 20, 16, 1 << 20
	start, size := d.Tell(), d.Size()
	if !d.Seekable() || start > size-least {
		return 0
	}
	defer func() { d.SeekTo(start) }()
	d.Skip(dateAt)
	first := dahuaDate(d.Uint32(little))
	end := size - min(mostEnd, size)
	d.SeekTo(end)
	data, err := d.exact(size - end)
	if err != nil {
		return 0
	}
	for i := len(data) - 8; i > 0; i -= 9 { // As in FFmpeg, the program does not examine all positions.
		if string(data[i:i+4]) != "dhav" {
			continue
		}
		at := int64(i) - int64(little.Uint32(data[i+4:])) + 8
		if at < 0 || at > int64(len(data)-least) {
			return 0
		}
		return 1000 * (dahuaDate(little.Uint32(data[at+dateAt:])) - first)
	}
	return 0
}

// readPart finds the next part and reads its header. The result is the size of the data, or zero if there is no data.
func (d *dahua) readPart() (int, error) {
	const header, fixed = 24, 20
	for d.Byte() != 'D' || d.Byte() != 'H' || d.Byte() != 'A' || d.Byte() != 'V' {
		if d.EOF() {
			return 0, io.EOF
		}
	}
	d.position = d.Tell() - 4
	d.kind = d.Byte()
	d.Skip(3)
	d.number = d.Uint32(little)
	size := d.int32()
	d.date = d.Uint32(little)
	if size < header {
		return 0, fmt.Errorf("a part has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	if d.kind == dahuaIgnored {
		return 0, d.Skip(int64(size - fixed))
	}
	d.count = d.half()
	extra := int(d.Byte())
	d.Skip(1)
	if err := d.readExtra(extra); err != nil {
		return 0, err
	}
	if size -= 8 + int(d.Tell()-d.position); size < 0 {
		return 0, fmt.Errorf("a part has no space for its header: %w", avutil.ErrInvalidData)
	}
	return size, nil
}

// readExtra reads the format of a stream from the variable part of a header.
//
// Parameters:
//   - left: the number of bytes.
func (d *dahua) readExtra(left int) error {
	readAudio := func() {
		d.channels, d.audioCode, d.sampleRate = int(d.Byte()), d.Byte(), 8000
		if i := int(d.Byte()); i < len(dahuaRates) {
			d.sampleRate = dahuaRates[i]
		}
	}
	for left > 0 {
		var err error
		switch kind := d.Byte(); kind {
		case 0x80:
			d.Skip(1)
			d.width, d.height = 8*int(d.Byte()), 8*int(d.Byte())
			left -= 4
		case 0x81:
			d.Skip(1)
			d.videoCodec, d.rate = d.Byte(), int(d.Byte())
			left -= 4
		case 0x82:
			d.Skip(3)
			d.width, d.height = d.half(), d.half()
			left -= 8
		case 0x83:
			readAudio()
			left -= 4
		case 0x8C:
			d.Skip(1)
			readAudio()
			err = d.Skip(3)
			left -= 8
		case 0x88, 0x91, 0x92, 0x93, 0x95, 0x9A, 0x9B, 0xB3:
			err = d.Skip(7)
			left -= 8
		case 0x84, 0x85, 0x8B, 0x94, 0x96, 0xA0, 0xB2, 0xB4:
			err = d.Skip(3)
			left -= 4
		default:
			d.in.Warn(fmt.Sprintf("Unknown type: %X, skipping rest of header.", kind))
			err = d.Skip(int64(left - 1))
			left = 0
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// addStream adds the stream of the last part.
//
// Parameters:
//   - t: the times of the stream.
//   - parameters: the format.
//   - code: the number of the codec in the file.
func (d *dahua) addStream(t *dahuaTimes, parameters avcodec.Parameters, code byte) {
	if parameters.ID == avcodec.None {
		d.in.Warn(fmt.Sprintf("Unknown %s codec %X", parameters.Type, code))
	}
	t.stream = d.in.AddStream(parameters, avutil.Rational{Num: 1, Den: 90000})
	t.stream.SetTimeBase(64, 1, 1000)
	t.stream.Duration, t.date = d.duration, avutil.NoTimestamp
}

func (d *dahua) readPacket(p *avcodec.Packet) error {
	for {
		size, err := 0, error(nil)
		if d.EOF() {
			return io.EOF
		}
		if size, err = d.readPart(); err != nil {
			return err
		}
		if size == 0 {
			continue
		}
		t := &d.video
		switch {
		case d.kind == dahuaAudio:
			if t = &d.audio; t.stream == nil {
				d.addStream(t, avcodec.Parameters{
					Type: avcodec.Audio, ID: dahuaSound[d.audioCode], Layout: avutil.ChannelLayout{Channels: d.channels}, SampleRate: d.sampleRate,
				}, d.audioCode)
			}
		case d.kind == dahuaKeyFrame && t.stream == nil:
			d.addStream(t, avcodec.Parameters{
				Type: avcodec.Video, ID: dahuaVideo[d.videoCodec], Width: d.width, Height: d.height,
			}, d.videoCodec)
			t.stream.AverageRate = avutil.Rational{Num: d.rate, Den: 1}
		}
		if t.stream == nil {
			d.Skip(int64(size))
			d.skipEnd()
			continue
		}
		if err := d.ReadPacket(p, size); err != nil {
			return err
		}
		p.Stream, p.Key, p.Duration = t.stream.Index, d.kind != dahuaPicture, 1
		p.PTS, p.Position = d.nextTime(t), d.position
		d.skipEnd()
		return nil
	}
}

// skipEnd reads the mark at the end of a part. The size of the part follows the mark.
func (d *dahua) skipEnd() {
	if d.Tag() == "dhav" {
		d.Skip(4)
	}
}

// nextTime calculates the time of the last part in milliseconds.
//
// Parameters:
//   - t: the times of the stream.
func (d *dahua) nextTime(t *dahuaTimes) int64 {
	const wrap = 65535
	date := dahuaDate(d.date)
	if t.date == date {
		difference := int64(d.count - t.count)
		if difference < 0 {
			difference += wrap
		}
		if difference == 0 && d.rate != 0 {
			difference = avutil.Rescale(int64(d.number)-t.number, 1000, int64(d.rate), avutil.RoundNearest)
		}
		t.time += difference
	} else {
		t.time = date * 1000
	}
	t.date, t.count, t.number = date, d.count, int64(d.number)
	return t.time
}

// seekEntry goes to an entry of the index. It fails if the entry is before the time, because the index is not complete.
//
// Parameters:
//   - s: the stream.
//   - time: the time.
//   - flags: the options.
func (d *dahua) seekEntry(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	i := s.Entries.Search(time, flags)
	if i < 0 || s.Entries[i].Time < time {
		return fmt.Errorf("the index does not contain the time %d: %w", time, avutil.ErrInvalidData)
	}
	if err := d.SeekTo(s.Entries[i].Position); err != nil {
		return err
	}
	for _, t := range []*dahuaTimes{&d.video, &d.audio} {
		t.time, t.date = s.Entries[i].Time, avutil.NoTimestamp
	}
	return nil
}

// openLuo sets the function for the DAT files of security cameras. Each packet has a header with the format of its stream.
func openLuo(f *file) error {
	const start = 0x2000
	f.in.NoHeader = true
	f.SeekTo(start)
	f.read = func(p *avcodec.Packet) error {
		position := f.Tell()
		if f.EOF() {
			return io.EOF
		}
		if mark := f.Tag(); mark != "liu " {
			return fmt.Errorf("a packet starts with %q: %w", mark, avutil.ErrInvalidData)
		}
		code, width, height, rate := f.int32(), f.int32(), f.int32(), f.int32()
		f.Skip(16)
		isKey := f.Uint32(little) == 1
		f.Skip(12)
		time := int64(f.Uint64(little))
		size := f.int32()
		f.Skip(64)
		if size == 0 {
			return io.EOF
		}
		var stream *avformat.Stream
		for _, s := range f.in.Streams {
			if s.Code == code {
				stream = s
				break
			}
		}
		if stream == nil {
			stream = f.in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: "h264", Width: width, Height: height},
				avutil.Rational{Num: 1, Den: 90000})
			stream.Code = code
			stream.SetTimeBase(64, 1, int64(rate))
		}
		if err := f.ReadPacket(p, size); err != nil {
			return err
		}
		p.Stream, p.PTS, p.Position, p.Key = stream.Index, time, position, isKey
		return nil
	}
	return nil
}

// These are the types of the packets of the LML video cards.
const (
	linux4KeyFrame = 0
	linux4Invalid  = 3
	linux4Audio    = 4
	linux4MostSize = 1 << 20
)

// probeLinux4 examines the start of a file.
func probeLinux4(start audiofile.Head) int {
	kind, size := start.Half(big, 2), start.Number(big, 4)
	if start.Half(big, 0) != 0 || kind > linux4Audio || kind == linux4Invalid || size == 0 || size > linux4MostSize {
		return 0
	}
	if kind == linux4Audio {
		if start.Half(big, 8)&0xFFFE == 0xFFFC {
			return avformat.ProbeScoreMax / 3
		}
		return 0
	}
	if start.Has(8, "\x00\x00\x01") {
		return avformat.ProbeScoreMax / 5
	}
	return 0
}

// openLinux4 sets the function for the data of LML video cards for Linux. The size of each packet is a multiple of 512 bytes.
func openLinux4(f *file) error {
	const header, unit = 8, 512
	f.addVideo("mpeg4", 0, 0, 1001, 30000).Parsing = avformat.ParseHeaders
	f.in.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: "mp2"}, avutil.Rational{Num: 1, Den: 90000}).Parsing = avformat.ParseHeaders
	f.read = func(p *avcodec.Packet) error {
		f.Big16() // The number of the channel.
		kind, size := f.Big16(), f.Big32()
		if kind > linux4Audio || kind == linux4Invalid || size > linux4MostSize || size <= header {
			return fmt.Errorf("a packet has the type %d and %d bytes: %w", kind, size, avutil.ErrInvalidData)
		}
		if err := f.ReadPacket(p, int(size-header)); err != nil {
			return err
		}
		f.Skip(int64(-size & (unit - 1)))
		if p.Key = kind == linux4KeyFrame; kind == linux4Audio {
			p.Stream = 1
		}
		return nil
	}
	return nil
}

// mxpeg reads the pictures of Mobotix cameras. The file is a sequence of JPEG files, and a special segment of JPEG contains audio.
type mxpeg struct {
	*file
	buffer  []byte
	next    int // The position in the buffer.
	left    int // The number of valid bytes after the position.
	picture int // The start of the picture in the buffer, or -1.
	time    int64
}

func openMxPEG(f *file) error {
	const microseconds = 1_000_000
	m := &mxpeg{file: f, picture: -1, time: avutil.NoTimestamp}
	f.read = m.readPacket
	f.addVideo("mxpeg", 0, 0, 1, microseconds)
	audio := f.addAudio("pcm_alaw", 8000, 1, 8)
	audio.BlockAlign = 1
	audio.SetTimeBase(64, 1, microseconds)
	return nil
}

// fill reads bytes until there is a number of valid bytes after the position.
//
// Parameters:
//   - size: the number of bytes.
func (m *mxpeg) fill(size int) error {
	const padding = 64
	if missing := m.next + size + padding - len(m.buffer); missing > 0 {
		m.buffer = append(m.buffer, make([]byte, missing)...)
	}
	n := m.Read(m.buffer[m.next+m.left : m.next+size])
	if n == 0 {
		return io.EOF
	}
	m.left += n
	clear(m.buffer[m.next+m.left:][:padding])
	return nil
}

// restart moves the valid bytes to the start of the buffer if the used part of the buffer is larger than them.
//
// Parameters:
//   - used: the size of the used part.
func (m *mxpeg) restart(used int) {
	if used > m.left {
		copy(m.buffer, m.buffer[m.next:m.next+m.left])
		m.next = 0
	}
}

// These are the markers of JPEG.
const (
	jpegFirstFrame = 0xC0
	jpegLastFrame  = 0xCF
	jpegStart      = 0xD8
	jpegEnd        = 0xD9
	jpegScan       = 0xDA
	jpegAudio      = 0xED // The segment APP13.
	jpegComment    = 0xFE
)

func (m *mxpeg) readPacket(p *avcodec.Packet) error {
	const block, after = 1024, 3 // The program examines a byte only if there are three more bytes after it.
	for !m.EOF() {
		if m.left <= after {
			if err := m.fill(block + after); err != nil {
				return err
			}
		}
		end := m.next + m.left
		limit := end
		if m.left > after {
			limit -= after
		}
		start := bytes.IndexByte(m.buffer[m.next:limit], 0xFF)
		if start < 0 {
			if limit == end {
				break
			}
			m.next, m.left = limit, after
			continue
		}
		start += m.next
		marker := m.buffer[start+1]
		if limit == end && (start >= limit-1 || marker != jpegEnd) {
			break
		}
		m.next = start + 2
		m.left = end - m.next
		switch {
		case marker == jpegStart:
			m.picture = start
		case marker == jpegEnd:
			if m.picture < 0 {
				m.in.Warn("Found EOI before SOI, skipping")
				continue
			}
			if m.picture > m.next {
				return fmt.Errorf("a picture contains audio: %w", avutil.ErrInvalidData)
			}
			p.SetBuffer(nil, bytes.Clone(m.buffer[m.picture:m.next]))
			p.PTS, p.DTS, p.Position = m.time, m.time, -1
			m.restart(m.picture)
			m.picture = -1
			return nil
		case marker >= jpegFirstFrame && marker <= jpegLastFrame || marker >= jpegScan && marker <= jpegComment:
			if isAudio, err := m.readSegment(p, marker, start); err != nil || isAudio {
				return err
			}
		}
	}
	return io.EOF
}

// readSegment reads a segment with a size. The result is true if it contains audio.
//
// Parameters:
//   - p: receives the audio.
//   - marker: the marker of the segment.
//   - start: the position of the marker in the buffer.
func (m *mxpeg) readSegment(p *avcodec.Packet, marker byte, start int) (isAudio bool, err error) {
	const audioHeader, textHeader = 16, 18
	size := int(big.Uint16(m.buffer[m.next:]))
	if size < 2 {
		return false, fmt.Errorf("a segment has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	if m.left < size {
		if err := m.fill(size); err != nil {
			return false, err
		}
		if m.left < size {
			return false, io.EOF
		}
	}
	m.next += size
	m.left -= size
	segment := m.buffer[start:]
	switch {
	case marker == jpegAudio && size >= audioHeader:
		p.SetBuffer(nil, bytes.Clone(segment[audioHeader:size+2]))
		p.PTS = int64(little.Uint64(segment[8:]))
		p.Stream, p.DTS, p.Position = 1, p.PTS, -1
		m.restart(start)
		return true, nil
	case marker == jpegComment && size >= textHeader && string(segment[4:7]) == "MXF":
		m.time = int64(little.Uint64(segment[12:])) // The time of the picture.
	}
	return false, nil
}

// openLVF reads the header of a file with one video stream and one audio stream.
func openLVF(f *file) error {
	const mostStreams, firstPacket = 2, 2048 + 8
	f.Skip(16)
	if streams := f.Uint32(little); streams == 0 || streams > mostStreams {
		return fmt.Errorf("the file has %d streams: %w", streams, avutil.ErrInvalidData)
	}
	f.read = func(p *avcodec.Packet) error { return readLVF(f, p) }
	f.Skip(1012)
	for !f.EOF() {
		mark, size := f.Tag(), int64(f.Uint32(little))
		next := f.Tell() + size
		s := avcodec.Parameters{}
		switch mark {
		case "00fm":
			f.Skip(4)
			s.Type, s.Width, s.Height = avcodec.Video, f.int32(), f.int32()
			f.Skip(4)
			s.Tag = f.Uint32(little)
			s.ID = avformat.CodecFor(riff.VideoTags, s.Tag)
		case "01fm":
			s.Type, s.Tag = avcodec.Audio, uint32(f.half())
			s.Layout.Channels, s.SampleRate = f.half(), f.half()
			f.Skip(8)
			s.BitsPerCodedSample = int(f.Byte())
			s.ID = avformat.CodecFor(riff.AudioTags, s.Tag)
		case "\x00\x00\x00\x00":
			f.SeekTo(firstPacket)
			return nil
		default:
			return fmt.Errorf("the chunk %q is not known: %w", mark, avutil.ErrUnsupported)
		}
		f.in.AddStream(s, avutil.Rational{Num: 1, Den: 90000}).SetTimeBase(32, 1, 1000)
		f.SeekTo(next)
	}
	return io.EOF
}

// readLVF reads a packet of an LVF file.
//
// Parameters:
//   - f: the file.
//   - p: receives the packet.
func readLVF(f *file, p *avcodec.Packet) error {
	const header, isKey, end = 8, 1 << 12, 0xFFFFFFFF
	position := f.Tell()
	for !f.EOF() {
		mark, size := f.Tag(), f.Uint32(little)
		if size == end {
			return io.EOF
		}
		stream := 0
		switch mark {
		case "00dc":
		case "01wb":
			stream = 1
		default:
			if err := f.Skip(int64(size)); err != nil {
				return err
			}
			continue
		}
		if size < header || stream >= len(f.in.Streams) {
			return fmt.Errorf("a packet of stream %d has %d bytes: %w", stream, size, avutil.ErrInvalidData)
		}
		time, flags := int64(f.Uint32(little)), f.Uint32(little)
		err := f.ReadPacket(p, int(int32(size-header)))
		p.Stream, p.PTS, p.Position, p.Key = stream, time, position, flags&isKey != 0
		return err
	}
	return io.EOF
}

// These are the types of the pictures in Cine files.
const (
	cineUsual = 0
	cineBayer = 2 // The pictures contain the values of the sensor.
)

// cineFormats contains the pixel formats for each number of bits.
var cineFormats = map[uint16]avutil.PixelFormat{
	8: avutil.PixelFormatGRAY8, 16: avutil.PixelFormatGRAY16LE, 24: avutil.PixelFormatBGR24, 48: avutil.PixelFormatBGR48LE,
}

// cineBayerFormats contains the pixel formats for the order of the colors. The first format has 8 bits, and the second format has
// 16 bits.
var cineBayerFormats = map[uint32][2]avutil.PixelFormat{
	3: {avutil.PixelFormatBAYERGBRG8, avutil.PixelFormatBAYERGBRG16LE},
	4: {avutil.PixelFormatBAYERRGGB8, avutil.PixelFormatBAYERRGGB16LE},
	5: {avutil.PixelFormatBAYERGRBG8, avutil.PixelFormatBAYERGRBG16LE},
	6: {avutil.PixelFormatBAYERBGGR8, avutil.PixelFormatBAYERBGGR16LE},
}

// bottomUp is the extradata for uncompressed pictures that start with the last line.
const bottomUp = "BottomUp\x00"

// openCine reads the header of a file from a Phantom camera.
func openCine(f *file) error {
	const packed, setupMark, leastSetup, mostText = 0x100, 0x5453, 0x163C, 4096
	s := f.addVideo(avcodec.RawVideo, 0, 0, 1, 1)
	f.Skip(4)
	compression := f.half()
	if version := f.half(); version != 1 {
		return fmt.Errorf("unknown version %d: %w", version, avutil.ErrInvalidData)
	}
	f.Skip(12)
	frames := f.Uint32(little)
	s.Duration = int64(frames)
	picture, setup, index := int64(f.Uint32(little)), int64(f.Uint32(little)), int64(f.Uint32(little))

	f.SeekTo(picture + 4)
	s.Width, s.Height = f.int32(), f.int32()
	planes, bits, layout := f.half(), uint16(f.half()), f.Uint32(little)
	format, known := cineFormats[bits]
	if planes != 1 || !known || layout != 0 && layout != packed {
		return fmt.Errorf("pictures with %d planes, %d bits and the compression 0x%x are not supported: %w", planes, bits, layout, avutil.ErrInvalidData)
	}
	if layout == packed {
		s.Tag = avformat.MakeTag("BIT\x00")
	}

	f.SeekTo(setup + 140)
	if mark, size := f.half(), f.half(); mark != setupMark || size < leastSetup {
		return fmt.Errorf("the settings of the camera have %d bytes: %w", size, avutil.ErrInvalidData)
	}
	f.Skip(616)
	if isFlipped := f.Uint32(little) != 0; isFlipped == (layout == packed) {
		s.Extradata = []byte(bottomUp)
	}
	f.Skip(4)
	s.SetTimeBase(64, 1, int64(f.Uint32(little)))
	f.Skip(20)
	// setNumbers reads numbers for the metadata.
	setNumbers := func(alsoZero bool, keys ...string) {
		for _, key := range keys {
			if value := f.int32(); value != 0 || alsoZero {
				s.Metadata.Set(key, strconv.Itoa(value))
			}
		}
	}
	setNumbers(false, "camera_version", "firmware_version", "software_version", "recording_timezone")
	colors := f.Uint32(little) & 0xFFFFFF
	setNumbers(true, "brightness", "contrast", "gamma")
	f.Skip(28)
	for _, key := range []string{"wbgain[0].r", "wbgain[0].b"} {
		s.Metadata.Set(key, fmt.Sprintf("%f", math.Float32frombits(f.Uint32(little))))
	}
	f.Skip(36)
	s.BitsPerCodedSample = f.int32()
	switch bayer, known := cineBayerFormats[colors]; {
	case compression == cineUsual:
		s.PixelFormat = format
	case compression == cineBayer && known && bits <= 16:
		s.PixelFormat = bayer[bits/16]
	default:
		return fmt.Errorf("the compression %d with the colors %d is not supported: %w", compression, colors, avutil.ErrInvalidData)
	}
	f.Skip(668)
	setNumbers(false, "shutter_ns")
	f.Skip(24)
	text, used := f.Text(mostText, mostText)
	f.Skip(mostText - used)
	if text != "" {
		s.Metadata.Set("description", text)
	}
	f.Skip(1176)
	setNumbers(true, "enable_crop", "crop_left", "crop_top", "crop_right", "crop_bottom")

	f.SeekTo(index)
	for i := range int64(frames) {
		position := int64(f.Uint64(little))
		if f.EOF() || position < 0 {
			return fmt.Errorf("the index is not correct: %w", avutil.ErrInvalidData)
		}
		s.AddEntry(avformat.IndexEntry{Position: position, Time: i, Key: true})
	}
	c := &cine{file: f}
	f.read, f.seek = c.readPacket, c.seekFrame
	return nil
}

// cine reads the pictures of a Cine file.
type cine struct {
	*file
	frame uint64
	end   int64 // The end of the file if the program found it, or zero.
}

func (c *cine) readPacket(p *avcodec.Packet) error {
	const least = 8
	entries := c.in.Streams[0].Entries
	if c.frame >= uint64(len(entries)) {
		return io.EOF
	}
	start := entries[c.frame].Position
	if err := c.SeekTo(start); err != nil {
		return err
	}
	header := int64(c.int32())
	if header < least {
		return fmt.Errorf("the header of a picture has %d bytes: %w", header, avutil.ErrInvalidData)
	}
	c.Skip(header - least)
	size := int64(c.int32())
	if c.EOF() || size < 0 {
		return fmt.Errorf("a picture has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	if c.end != 0 && start+header+size > c.end {
		size = int64(int32(c.end - start - header))
	}
	if err := c.ReadPacket(p, int(size)); err != nil {
		return err
	}
	if n := int64(len(p.Data)); n != size {
		c.end = start + header + n
	}
	p.PTS, p.Key = int64(c.frame), true
	c.frame++
	return nil
}

// seekFrame selects the next frame.
//
// Parameters:
//   - time: the number of the frame.
//   - flags: the options.
func (c *cine) seekFrame(_ *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	if flags&avformat.SeekByte != 0 || !c.Seekable() {
		return avutil.ErrUnsupported
	}
	c.frame = uint64(time)
	return nil
}
