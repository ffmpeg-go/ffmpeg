// Muxer for GXF files
// Copyright (c) 2006 SmartJog S.A., Baptiste Coudurier <baptiste dot coudurier at smartjog dot com>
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

// Ported to Go from libavformat/gxfenc.c in FFmpeg 9.1.

package gxf

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

const (
	soundSamples = 32768 // The number of samples in an audio packet.
	soundSize    = 2 * soundSamples
	mapInterval  = 100 // The number of packets from one MAP packet to the next one.
	directory    = "EXT:/PDR/default/"
	trackPath    = directory + "ES."
	notUsed      = math.MaxUint32 - 1 // The value for properties that audio does not have.
)

// These are the types of the tracks in the UMF packet.
const (
	umfMJPEG = iota + 1
	umfAudio
	umfTimecode
	umfMPEG2
	umfDV25
	umfDV50
	umfMPEG1 = 9
)

// These are the flags of the material.
const (
	flagPAL      = 0x40
	flagNTSC     = 0x80
	flagDV25     = 0x1000
	flagDV50     = 0x2000
	flagMJPEG    = 0x4000
	flagMPEG2    = 0x8000
	flagSimple   = 0x80000 // The material is a simple clip.
	flagTimecode = 0x200000
	flagSound    = 0x4000000 // The audio has 16 bits.
)

// mediaTypes contains the types of the tracks. The value for video is for NTSC, and the next value is for PAL.
var mediaTypes = map[avcodec.ID]uint16{
	avcodec.MJPEG: 3, "pcm_s24le": 9, avcodec.PCMS16LE: 10, avcodec.MPEG2Video: 11, "dvvideo": 13, "ac3": 17, avcodec.MPEG1Video: 22,
}

// lineCodes contains the numbers for the heights of a picture.
var lineCodes = map[int]uint32{480: 1, 512: 1, 576: 2, 608: 2, 1080: 4, 720: 6}

// track contains the properties of a track in the file.
type track struct {
	stream  *avformat.Stream // It is nil for the timecode track.
	packets int64
	umfType uint32
	size    uint32 // The number of bits of a sample, or the bit rate of video.
	rate    uint32 // The sample rate, or the number of fields in one second.
	media   uint16 // The type of the media packets.
	name    uint16 // The last two characters of the name.
	frames  uint32 // The number of the frame rate.
	lines   uint32
	fields  uint32

	pictures [4]int // The number of pictures of each type. The index is the type in the MPEG stream.
	perGOP   int    // The number of P pictures for each I picture.
	betweenP int    // The number of B pictures for each P picture.
	firstGOP int    // It is 1 if the first group of pictures is closed, and -1 if the program did not find the group yet.
}

// timecode is the time of the first frame.
type timecode struct {
	hours, minutes, seconds, fields int
	drop                            uint32
}

// code returns the number for the file.
func (t timecode) code() uint32 {
	return t.drop<<29 | uint32(t.hours)<<24 | uint32(t.minutes)<<16 | uint32(t.seconds)<<8 | uint32(t.fields)
}

// part is a section of the UMF packet.
type part struct{ position, size uint32 }

// muxer writes GXF files. At the end, it writes the packets with the descriptions again, because they contain the duration.
type muxer struct {
	*avformat.Writer
	out     *avformat.Output
	tracks  []*track // The last one is the timecode track.
	base    avutil.Rational
	flags   uint32
	fields  uint32 // The number of fields in the file.
	sounds  uint16 // The number of audio tracks.
	movies  uint16 // The number of MPEG tracks.
	start   timecode
	created int64
	index   []uint32 // The positions of the video packets.
	maps    []int64  // The positions of the MAP packets.
	packets int      // The number of packets since the last MAP packet.

	umfStart            int64 // The position of the first byte after the header of the UMF packet.
	umfSize             uint32
	umfTracks, umfMedia part
}

func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	return &muxer{Writer: out.Writer, out: out}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	if !m.Seekable() {
		return errors.New("the output must be a file that the program can change")
	}
	m.flags = flagSimple | flagTimecode
	code, hasCode := m.out.Metadata.Get("timecode")
	names := map[byte]uint8{}
	var video *track
	letter := byte(0) // As in FFmpeg, a data stream has the letter of the stream before it.
	for i, s := range m.out.Streams {
		t := &track{stream: s, media: mediaTypes[s.ID]}
		var err error
		switch s.Type {
		case avcodec.Audio:
			letter, err = m.addSound(t)
		case avcodec.Video:
			if i != 0 {
				return errors.New("the video must be the first stream")
			}
			letter, err = m.addVideo(t)
			if video = t; !hasCode {
				code, hasCode = s.Metadata.Get("timecode")
			}
		}
		if err != nil {
			return err
		}
		t.name = uint16(letter)<<8 | uint16('0'+names[letter])
		names[letter]++
		m.tracks = append(m.tracks, t)
	}
	codes := &track{}
	if video != nil {
		if hasCode {
			if err := m.parseTimecode(code); err != nil {
				return err
			}
		}
		codes = &track{
			media: timecodePAL, rate: video.rate, name: 'T'<<8 | '0', umfType: umfTimecode, frames: video.frames, lines: video.lines, size: 16,
			fields: video.fields,
		}
		if video.rate == 60 {
			codes.media = timecodeNTSC
		}
	}
	m.tracks = append(m.tracks, codes)
	m.readDate()
	m.maps = append(m.maps, m.Tell())
	m.writeDescriptions()
	m.packets = 3
	return m.Err()
}

// readDate reads the creation time from the metadata.
func (m *muxer) readDate() {
	text, found := m.out.Metadata.Get("creation_time")
	if !found {
		return
	}
	date, err := avutil.ParseDate(text)
	if err != nil {
		m.out.Warn("Failed to parse creation_time " + text)
		return
	}
	m.created = date.UnixMicro() / 1_000_000
}

// addSound sets the properties of an audio track. The result is the letter for its name.
//
// Parameters:
//   - t: the track.
func (m *muxer) addSound(t *track) (byte, error) {
	s := t.stream
	switch {
	case s.ID != avcodec.PCMS16LE:
		return 0, fmt.Errorf("the audio codec %s is not possible in GXF files, only pcm_s16le", s.ID)
	case s.SampleRate != soundRate:
		return 0, fmt.Errorf("the sample rate %d is not possible in GXF files, only %d", s.SampleRate, soundRate)
	case s.Layout.Channels != 1:
		return 0, errors.New("each audio track of a GXF file must have one channel")
	}
	s.SetTimeBase(64, 1, soundRate)
	t.umfType, t.rate, t.size, t.frames, t.lines, t.fields = umfAudio, soundRate, 16, notUsed, notUsed, notUsed
	m.sounds++
	m.flags |= flagSound
	return 'A', m.out.AddFilter(s, "pcm_rechunk", map[string]string{"n": fmt.Sprint(soundSamples)})
}

// addVideo sets the properties of the video track. The result is the letter for its name.
//
// Parameters:
//   - t: the track.
func (m *muxer) addVideo(t *track) (byte, error) {
	s := t.stream
	switch s.Height {
	case 480, 512:
		t.frames, t.rate, m.base = 5, 60, avutil.Rational{Num: 1001, Den: 60000}
		m.flags |= flagNTSC
	case 576, 608:
		t.frames, t.rate, m.base = 6, 50, avutil.Rational{Num: 1, Den: 50}
		t.media++
		m.flags |= flagPAL
	default:
		return 0, fmt.Errorf("the picture height %d is not possible in GXF files, only 480, 512, 576 and 608", s.Height)
	}
	s.SetTimeBase(64, int64(m.base.Num), int64(m.base.Den))
	t.lines, t.size, t.fields = lineCodes[s.Height], uint32(s.BitRate), 2
	switch s.ID {
	case avcodec.MJPEG:
		t.umfType = umfMJPEG
		m.flags |= flagMJPEG
		return 'J', nil
	case avcodec.MPEG1Video:
		t.umfType = umfMPEG1
		m.movies++
		return 'L', nil
	case avcodec.MPEG2Video:
		t.umfType, t.firstGOP = umfMPEG2, -1
		m.movies++
		m.flags |= flagMPEG2
		return 'M', nil
	case "dvvideo":
		if s.PixelFormat == avutil.PixelFormatYUV422P {
			t.umfType = umfDV50
			t.media += 2
			m.flags |= flagDV50
			return 'E', nil
		}
		t.umfType = umfDV25
		m.flags |= flagDV25
		return 'D', nil
	}
	return 0, fmt.Errorf("the video codec %s is not possible in GXF files", s.ID)
}

// parseTimecode reads the time of the first frame.
//
// Parameters:
//   - text: the timecode, such as 01:00:00:00.
func (m *muxer) parseTimecode(text string) error {
	t, separator := &m.start, byte(0)
	if cscan.Scan(text, "%d:%d:%d%c%d", &t.hours, &t.minutes, &t.seconds, &separator, &t.fields) != 5 {
		return fmt.Errorf("the timecode %q is not correct, use hh:mm:ss:ff", text)
	}
	for _, limit := range []struct{ value, most int }{{t.hours, 31}, {t.minutes, 255}, {t.seconds, 255}, {t.fields, 127}} {
		if limit.value < 0 || limit.value > limit.most {
			return fmt.Errorf("the timecode %q is not possible", text)
		}
	}
	t.fields *= 2
	if separator != ':' {
		t.drop = 1
	}
	return nil
}

// patch writes a value at an earlier position.
//
// Parameters:
//   - position: the position.
//   - write: writes the value.
func (m *muxer) patch(position int64, write func()) {
	end := m.Tell()
	m.SeekTo(position)
	write()
	m.SeekTo(end)
}

// writePacket writes a packet and its header. It adds zeros until the size is a multiple of 4.
//
// Parameters:
//   - kind: the type of the packet.
//   - write: writes the contents.
func (m *muxer) writePacket(kind byte, write func()) {
	start := m.Tell()
	m.WriteString(leader)
	m.Byte(kind)
	m.Zeros(4)
	m.WriteString(trailer)
	write()
	m.Zeros(int(-(m.Tell() - start) & 3))
	size := m.Tell() - start
	m.patch(start+int64(len(leader))+1, func() { m.Big32(uint32(size)) })
}

// writeSection writes a section of the MAP packet. It starts with its size.
//
// Parameters:
//   - write: writes the contents.
func (m *muxer) writeSection(write func()) {
	start := m.Tell()
	m.Big16(0)
	write()
	size := m.Tell() - start - 2
	m.patch(start, func() { m.Big16(uint16(size)) })
}

// tag32 writes a tag with a number.
//
// Parameters:
//   - tag: the tag.
//   - value: the number.
func (m *muxer) tag32(tag byte, value uint32) {
	m.Byte(tag)
	m.Byte(4)
	m.Big32(value)
}

// writeDescriptions writes the packets at the start of the file.
func (m *muxer) writeDescriptions() {
	m.writePacket(mapPacket, m.writeMap)
	m.writePacket(indexPacket, m.writeIndex)
	m.writePacket(umfPacket, m.writeUMF)
}

// writeMap writes the contents of a MAP packet.
func (m *muxer) writeMap() {
	m.Big16(0xE0FF) // The version.
	m.writeSection(func() {
		name := m.out.Address[strings.LastIndexByte(m.out.Address, '/')+1:]
		m.Byte(materialName)
		m.Byte(byte(len(directory) + len(name) + 1))
		m.WriteString(directory + name + "\x00")
		m.tag32(firstField, 0)
		m.tag32(lastField, m.fields)
		m.tag32(markIn, 0)
		m.tag32(markOut, m.fields)
		m.tag32(materialSize, uint32(m.Size()/indexUnit))
	})
	m.writeSection(func() {
		for i, t := range m.tracks {
			m.Byte(byte(t.media + 0x80))
			m.Byte(byte(i + 0xC0))
			m.writeSection(func() { m.writeTrack(t) })
		}
	})
}

// writeTrack writes the description of a track in a MAP packet.
//
// Parameters:
//   - t: the track.
func (m *muxer) writeTrack(t *track) {
	m.Byte(trackName)
	m.Byte(byte(len(trackPath) + 3))
	m.WriteString(trackPath)
	m.Big16(t.name)
	m.Byte(0)

	extra := uint64(0)
	switch t.umfType {
	case umfTimecode:
		extra = uint64(m.start.code())
	case umfDV25, umfDV50:
		const isValid, isDVCAM = 0x40000000, 1
		if extra = isValid; t.stream.PixelFormat == avutil.PixelFormatYUV420P {
			extra |= isDVCAM
		}
	}
	if t.umfType == umfMPEG1 || t.umfType == umfMPEG2 {
		text := t.describeMPEG()
		m.Byte(trackMPEG)
		m.Byte(byte(len(text)))
		m.WriteString(text)
	} else {
		m.Byte(trackExtra)
		m.Byte(8)
		m.Uint64(extra)
	}
	m.tag32(trackVersion, 0)
	m.tag32(trackRate, t.frames)
	m.tag32(trackLines, t.lines)
	m.tag32(trackFields, t.fields)
}

// chroma returns the number for the resolution of the colors: 1 for 4:2:0, and 2 for 4:2:2.
func (t *track) chroma() uint32 {
	if t.stream.PixelFormat == avutil.PixelFormatYUV422P {
		return 2
	}
	return 1
}

// isClosed returns 1 if the first group of pictures is closed.
func (t *track) isClosed() uint32 { return uint32(max(t.firstGOP, 0)) }

// describeMPEG returns the text that describes an MPEG stream.
func (t *track) describeMPEG() string {
	const intra, predicted, bidirectional = 1, 2, 3
	const most = 9 // The numbers must have only one digit.
	ratio := func(a, b int) int { return min((a+b-1)/b, most) }
	if pictures := &t.pictures; pictures[intra] > 0 {
		t.perGOP = ratio(pictures[predicted], pictures[intra])
		if pictures[predicted] > 0 {
			t.betweenP = ratio(pictures[bidirectional], pictures[predicted])
		}
	}
	line := 23 // The first line of the picture in the television signal.
	switch t.stream.Height {
	case 512, 608:
		line = 7
	case 480:
		line = 20
	}
	return fmt.Sprintf("Ver 1\nBr %.6f\nIpg 1\nPpi %d\nBpiop %d\nPix 0\nCf %d\nCg %d\nSl %d\nnl16 %d\nVi 1\nf1 1\n\x00",
		float32(t.stream.BitRate), t.perGOP, t.betweenP, t.chroma(), t.isClosed(), line, (t.stream.Height+15)/16)
}

// writeIndex writes the contents of the FLT packet. Its size does not change.
func (m *muxer) writeIndex() {
	fields := int(m.fields+1)/indexMost + 1
	count := int(m.fields) / fields
	m.Uint32(uint32(fields))
	m.Uint32(uint32(count))
	if len(m.index) == 0 {
		count = 0
	}
	for i := range count {
		m.Uint32(m.index[i*fields/2])
	}
	m.Zeros(4 * (indexMost - count))
}

// numbers writes a list of numbers.
//
// Parameters:
//   - values: the numbers.
func (m *muxer) numbers(values ...uint32) {
	for _, value := range values {
		m.Uint32(value)
	}
}

// section writes a section of the UMF packet and keeps its position.
//
// Parameters:
//   - p: receives the position and the size.
//   - write: writes the section.
func (m *muxer) section(p *part, write func()) {
	start := m.Tell()
	p.position = uint32(start - m.umfStart)
	write()
	p.size = uint32(uint16(m.Tell() - start))
}

// writeUMF writes the contents of the UMF packet. The positions of the sections are correct when the program writes the packet again.
func (m *muxer) writeUMF() {
	const version, onlyPacket = 3, 3
	m.Byte(onlyPacket)
	m.Big32(m.umfSize)
	m.umfStart = m.Tell()
	count := uint32(len(m.tracks))
	m.numbers(m.umfSize, version, count, m.umfTracks.position, m.umfTracks.size, count, m.umfMedia.position, m.umfMedia.size, m.umfSize, 0, 0, 0)
	m.writeMaterial()
	m.section(&m.umfTracks, func() {
		for _, t := range m.tracks {
			m.Uint16(t.name)
			m.Uint16(1)
		}
	})
	m.section(&m.umfMedia, func() {
		for _, t := range m.tracks {
			m.writeMedia(t)
		}
	})
	m.umfSize = uint32(m.Tell() - m.umfStart)
}

// writeMaterial writes the description of the material in the UMF packet.
func (m *muxer) writeMaterial() {
	rate := uint64(50)
	if m.base.Den == 60000 {
		rate = 60
	}
	t := &m.start
	end := uint64(m.fields) + (uint64(t.hours)*3600+uint64(t.minutes)*60+uint64(t.seconds))*rate + uint64(t.fields)
	last := timecode{
		hours: int(end / (rate * 3600) % 24), minutes: int(end / (rate * 60) % 60), seconds: int(end / rate % 60), fields: int(end % rate), drop: t.drop,
	}
	m.numbers(m.flags, m.fields, m.fields, 0, m.fields, t.code(), last.code())
	m.Uint64(uint64(m.created))
	m.Uint64(uint64(m.created))
	for _, value := range []uint16{0, 0, m.sounds, 1, 0, m.movies} {
		m.Uint16(value)
	}
}

// writeMedia writes the description of a track in the UMF packet.
//
// Parameters:
//   - t: the track.
func (m *muxer) writeMedia(t *track) {
	const nameSize, extraSize = 88, 32
	start := m.Tell()
	m.Uint16(0)
	m.Uint16(t.name)
	m.numbers(0, m.fields, 0, 0, m.fields)
	m.WriteString(trackPath)
	m.Big16(t.name)
	m.Zeros(nameSize - len(trackPath) - 2)
	m.numbers(t.umfType, t.rate, t.size, 0)
	switch t.umfType {
	case umfMPEG1, umfMPEG2:
		version := uint32(1)
		if t.umfType == umfMPEG2 {
			version = 2
		}
		m.numbers(t.chroma(), t.isClosed(), 3, 1, uint32(t.perGOP), uint32(t.betweenP), version, 0)
	case umfAudio:
		const fullLevel = 1.0
		m.Uint64(math.Float64bits(fullLevel))
		m.Uint64(math.Float64bits(fullLevel))
		m.Zeros(extraSize - 16)
	case umfDV25, umfDV50:
		const isDVCAM = 0x20
		if t.stream.PixelFormat == avutil.PixelFormatYUV420P {
			m.Uint32(isDVCAM)
		} else {
			m.Uint32(0)
		}
		m.Zeros(extraSize - 4)
	}
	if t.stream == nil { // The timecode track. A file without video also has this section.
		m.Uint32(m.start.drop)
		m.Zeros(extraSize - 4)
	}
	size := m.Tell() - start
	m.patch(start, func() { m.Uint16(uint16(size)) })
}

// examine finds the type of an MPEG-2 picture, and it finds out if the first group of pictures is closed.
//
// Parameters:
//   - data: the picture.
func (t *track) examine(data []byte) int {
	const picture, group = 0x100, 0x1B8
	i := 0
	for state := uint32(math.MaxUint32); i < len(data)-4 && state != picture; i++ {
		state = state<<8 | uint32(data[i])
		if state == group && t.firstGOP == -1 {
			t.firstGOP = int(data[i+4] >> 6 & 1)
		}
	}
	if i+1 < len(data) {
		return int(data[i+1] >> 3 & 7)
	}
	return 0
}

// field returns the number of the field for the time of an audio packet.
//
// Parameters:
//   - time: the time.
func (m *muxer) field(time int64) uint32 {
	return uint32(avutil.Rescale(time, int64(m.base.Den), soundRate*int64(m.base.Num), avutil.RoundUp))
}

// WritePacket implements [avformat.Muxer].
//
// Parameters:
//   - p: the packet.
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	t, position := m.tracks[p.Stream], uint32(m.Tell())/indexUnit
	isVideo := t.stream.Type == avcodec.Video
	padding := 0
	if t.umfType == umfMPEG2 {
		padding = -len(p.Data) & 3
	} else if !isVideo {
		padding = soundSize - len(p.Data)
	}
	m.writePacket(mediaPacket, func() {
		m.writeMediaHeader(t, p, len(p.Data)+padding)
		m.Write(p.Data)
		m.Zeros(padding)
	})
	if isVideo {
		m.index = append(m.index, position)
		m.fields += 2
	}
	if m.packets++; m.packets == mapInterval {
		m.maps = append(m.maps, m.Tell())
		m.writePacket(mapPacket, m.writeMap)
		m.packets = 0
	}
	return m.Err()
}

// writeMediaHeader writes the description of a media packet.
//
// Parameters:
//   - t: the track.
//   - p: the packet.
//   - size: the number of bytes with the padding.
func (m *muxer) writeMediaHeader(t *track, p *avcodec.Packet, size int) {
	const sound, intra, predicted, bidirectional = umfAudio, 1, 2, 3
	number := m.fields // The numbers of the frames are always even.
	if t.umfType == sound {
		number = m.field(p.DTS)
	}
	m.Byte(byte(t.media))
	m.Byte(byte(p.Stream))
	m.Big32(number)
	switch t.umfType {
	case umfAudio:
		m.Big32(uint32(uint16(size / 2)))
	case umfMPEG2:
		kind := t.examine(p.Data)
		if kind != intra && kind != bidirectional {
			kind = predicted
		}
		t.pictures[kind]++
		m.Byte(byte(0x0C + kind))
		m.Big24(uint32(size))
	case umfDV25, umfDV50:
		m.Byte(byte(size / 4096))
		m.Zeros(3)
	default:
		m.Big32(uint32(size))
	}
	m.Big32(number)
	m.Big16(0x0100) // The flags.
}

// PreparePacket implements [avformat.Interleaver]. Each video packet has two fields.
//
// Parameters:
//   - p: the packet.
func (m *muxer) PreparePacket(p *avcodec.Packet) {
	t, units := m.tracks[p.Stream], int64(soundSamples)
	if t.stream.Type == avcodec.Video {
		units = 2
	}
	p.DTS = t.packets * units
	p.PTS = p.DTS
	t.packets++
}

// Before implements [avformat.Interleaver]. For the same field, the audio must be before the video.
//
// Parameters:
//   - a, b: the packets.
func (m *muxer) Before(a, b *avcodec.Packet) bool {
	number := func(p *avcodec.Packet) int32 {
		if m.tracks[p.Stream].stream.Type == avcodec.Audio {
			return int32(m.field(p.DTS)) &^ 1
		}
		return int32(p.DTS)
	}
	first, second := number(a), number(b)
	return first < second || first == second && b.Stream < a.Stream
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	m.writePacket(endPacket, func() {})
	end := m.Tell()
	m.SeekTo(0)
	m.writeDescriptions()
	for _, position := range m.maps[1:] {
		m.SeekTo(position)
		m.writePacket(mapPacket, m.writeMap)
	}
	m.SeekTo(end)
	return m.Err()
}
