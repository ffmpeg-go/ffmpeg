// The formats of television receivers and television studios
// Copyright (c) 2007, 2008 Ivo van Poorten
// Copyright (c) 2010 Tomas Härdin
// Copyright (c) 2005 VLC authors and VideoLAN
// Copyright (c) 2005 by Neal Symms (tivo@freakinzoo.com) - February 2005
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavformat/pva.c, libavformat/lxfdec.c, and libavformat/ty.c in FFmpeg 9.1.

package oldvideo

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/mpegts"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "pva", LongName: "TechnoTrend PVA"},
	}, probePVA, openPVA)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "lxf", LongName: "VR native stream (LXF)"},
	}, isMark(lxfMark), openLXF)
	register(avformat.DemuxerDescriptor{
		Descriptor:    avformat.Descriptor{Name: "ty", LongName: "TiVo TY Stream", Extensions: []string{"ty", "ty+"}},
		Discontinuous: true,
	}, probeTiVo, openTiVo)
}

const pvaMost = 0x17F8 // The largest number of bytes in a PVA packet.

// checkPVA returns the size of a packet, or -1 if the header is not correct.
//
// Parameters:
//   - start: the header.
func checkPVA(start audiofile.Head) int {
	if len(start) < 8 || !start.Has(0, "AV") || start[2] == 0 || start[2] > 2 || start[4] != 0x55 || start[5]&0xE0 != 0 || start.Half(big, 6) > pvaMost {
		return -1
	}
	return int(start.Half(big, 6)) + 8
}

func probePVA(start audiofile.Head) int {
	size := checkPVA(start)
	switch {
	case size < 0:
		return 0
	case len(start) >= size+8 && checkPVA(start[size:]) >= 0:
		return avformat.ProbeScoreExtension
	}
	return avformat.ProbeScoreMax / 4
}

// pva reads the files of TechnoTrend television cards.
type pva struct {
	*file
	left int // The number of bytes that remain in the PES packet with audio.
}

// pvaPart is the header of a packet.
type pvaPart struct {
	stream, size int
	time         int64
}

func openPVA(f *file) error {
	for i, format := range []avcodec.Parameters{{Type: avcodec.Video, ID: avcodec.MPEG2Video}, {Type: avcodec.Audio, ID: "mp2"}} {
		s := f.in.AddStream(format, avutil.Rational{Num: 1, Den: 90000})
		s.WrapBits, s.Parsing = 32+i, avformat.ParseFull
		s.AddEntry(avformat.IndexEntry{Key: true})
	}
	v := &pva{file: f}
	f.read, f.time = v.readPacket, v.findTime
	return nil
}

func (v *pva) readPacket(p *avcodec.Packet) error {
	part, err := v.readHeader(true)
	if err == nil {
		err = v.ReadPacket(p, part.size)
	}
	if err != nil || len(p.Data) == 0 {
		return fmt.Errorf("a packet is not correct: %w", avutil.ErrInvalidData)
	}
	p.Stream, p.PTS = part.stream, part.time
	return nil
}

// readHeader reads the header of a packet.
//
// Parameters:
//   - recover: true to skip packets with audio that is not correct.
func (v *pva) readHeader(recover bool) (pvaPart, error) {
	const hasTime, reserved, videoPart, audioPart = 0x10, 0x55, 1, 2
	invalid := fmt.Errorf("the header of a packet is not correct: %w", avutil.ErrInvalidData)
	for {
		start := v.Tell()
		mark, kind := v.Big16(), int(v.Byte())
		v.Skip(1)
		check, flags, size := v.Byte(), v.Byte(), int(v.Big16())
		if mark != 'A'<<8|'V' || kind != videoPart && kind != audioPart {
			return pvaPart{}, invalid
		}
		if check != reserved && recover {
			v.in.Warn("a reserved byte of a packet is not correct")
		}
		if size > pvaMost {
			return pvaPart{}, invalid
		}
		part := pvaPart{stream: kind - 1, size: size, time: avutil.NoTimestamp}
		if kind == videoPart && flags&hasTime != 0 {
			part.time = int64(v.Big32())
			part.size -= 4
		} else if kind == audioPart {
			// A PES packet always starts at the start of a PVA packet.
			if v.left == 0 {
				again, err := v.readPES(&part)
				if again && recover {
					continue
				} else if err != nil {
					return pvaPart{}, err
				}
			}
			if v.left -= part.size; v.left < 0 {
				if recover {
					v.in.Warn("the audio is damaged")
				}
				v.left = 0
			}
		}
		if part.time != avutil.NoTimestamp {
			v.in.Streams[part.stream].AddEntry(avformat.IndexEntry{Position: start, Time: part.time, Key: true})
		}
		return part, nil
	}
}

// readPES reads the header of a PES packet with audio.
//
// Parameters:
//   - part: the packet. The function changes its size and its time.
//
// The result again is true if there is no header. The function then skips the packet.
func (v *pva) readPES(part *pvaPart) (again bool, err error) {
	const fixedSize = 9
	invalid := fmt.Errorf("the header of a PES packet is not correct: %w", avutil.ErrInvalidData)
	mark := v.Big24()
	v.Skip(1)
	size, flags, headerSize := int(v.Big16()), v.Big16(), int(v.Byte())
	if v.EOF() {
		return false, io.EOF
	}
	if mark != 1 || headerSize == 0 {
		v.Skip(int64(part.size - fixedSize))
		return true, invalid
	}
	header, err := v.Bytes(int64(headerSize))
	if err != nil {
		return false, invalid
	}
	part.size -= fixedSize + headerSize
	v.left = size - 3 - headerSize
	if flags&0x80 != 0 && header[0]&0xF0 == 0x20 {
		if headerSize < 5 {
			v.Skip(int64(part.size))
			return false, invalid
		}
		part.time = mpegts.ReadTime(header)
	}
	return false, nil
}

// findTime finds a packet with a time.
//
// Parameters:
//   - s: the stream.
//   - position: the position of the first packet that the function examines.
//   - limit: the largest distance.
func (v *pva) findTime(s *avformat.Stream, position, limit int64) (at, time int64) {
	end := int64(min(uint64(position+pvaMost*8), uint64(position)+uint64(limit)))
	time = avutil.NoTimestamp
	for position < end {
		time = avutil.NoTimestamp
		v.SeekTo(position)
		v.left = 0
		part, err := v.readHeader(false)
		if err != nil {
			position++
			continue
		}
		if part.stream == s.Index && part.time != avutil.NoTimestamp {
			time = part.time
			break
		}
		position = v.Tell() + int64(part.size)
	}
	v.left = 0
	return position, time
}

// lxf reads the files of the video servers of Leitch.
type lxf struct {
	*file
	video, audio *avformat.Stream
	frame        int64
	kind         uint32 // The type of the last packet.
	format       uint32 // The format of the last picture.
	extra        uint32 // The number of bytes after the data of a packet that is not for a stream.
}

// These are the values of LXF files.
const (
	lxfMark      = "LEITCH\x00\x00"
	lxfMost      = 256 // The largest size of the header of a packet.
	lxfHeader    = 120 // The size of the header of the file.
	lxfRate      = 48000
	lxfVideoPart = 0
	lxfAudioPart = 1
)

// lxfCodecs contains the video codecs. The index is the code in the file.
var lxfCodecs = []avcodec.ID{
	avcodec.MJPEG, avcodec.MPEG1Video, avcodec.MPEG2Video, avcodec.MPEG2Video, "dvvideo", "dvvideo", "dvvideo", avcodec.RawVideo, avcodec.RawVideo,
	avcodec.MPEG2Video,
}

func openLXF(f *file) error {
	x := &lxf{file: f}
	size, err := x.readHeader()
	if err != nil {
		return err
	}
	if size != lxfHeader {
		return fmt.Errorf("the header has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	data, err := f.Bytes(lxfHeader)
	if err != nil {
		return io.EOF
	}
	h := audiofile.Head(data)
	params := h.Number(little, 40)
	format := avcodec.Parameters{Type: avcodec.Video, ID: avcodec.None, Tag: params & 0xF, BitRate: 1_000_000 * int64(params>>14&0xFF)}
	if int(format.Tag) < len(lxfCodecs) {
		format.ID = lxfCodecs[format.Tag]
	}
	x.video = f.in.AddStream(format, avutil.Rational{Num: 1, Den: 90000})
	x.video.Duration, x.video.Parsing = int64(h.Number(little, 32)), avformat.ParseHeaders
	if params>>22&1 != 0 {
		f.in.Warn("the program does not read the VBI data")
	}
	x.audio = f.addAudio(avcodec.None, lxfRate, 0, 0)
	x.audio.Layout = avutil.ChannelLayout{Channels: 1 << (h.Number(little, 116)>>4&3 + 1)}
	f.Skip(int64(x.extra))
	f.read = x.readPacket
	return nil
}

// findMark finds the start of the next packet.
func (x *lxf) findMark() error {
	last, err := x.Bytes(int64(len(lxfMark)))
	if err != nil {
		return io.EOF
	}
	for string(last) != lxfMark {
		if x.EOF() {
			return io.EOF
		}
		last = append(last[1:], x.Byte())
	}
	return nil
}

// readHeader finds the next packet and reads its header. The result is the size of the data.
func (x *lxf) readHeader() (size int, err error) {
	if err := x.findMark(); err != nil {
		return 0, err
	}
	start, err := x.Bytes(8)
	if err != nil {
		return 0, io.EOF
	}
	version, headerSize := little.Uint32(start), little.Uint32(start[4:])
	least, position := uint32(60), 16
	if version != 0 {
		least, position = 72, 24
	}
	if headerSize < least || headerSize > lxfMost || headerSize&3 != 0 {
		return 0, fmt.Errorf("the header of a packet has %d bytes: %w", headerSize, avutil.ErrInvalidData)
	}
	const before = 16 // The mark, the version and the size.
	data, err := x.Bytes(int64(headerSize) - before)
	if err != nil {
		return 0, io.EOF
	}
	h := audiofile.Head(data)
	x.kind, x.extra = h.Number(little, 0), 0
	switch x.kind {
	case lxfVideoPart:
		x.format, size = h.Number(little, position), int(int32(h.Number(little, position+4)))
		x.Skip(int64(h.Number(little, position+12)) + int64(h.Number(little, position+20))) // VBI data and metadata.
	case lxfAudioPart:
		if x.audio == nil {
			break
		}
		if version == 0 {
			position += 8
		}
		if size, err = x.setAudio(h.Number(little, position), h.Number(little, position+4), int(int32(h.Number(little, position+8)))); err != nil {
			return 0, err
		}
	default:
		size = int(int32(h.Number(little, position+4)))
		if h.Number(little, position) == 1 {
			x.extra = h.Number(little, position+8)
		}
	}
	if size < 0 {
		return 0, fmt.Errorf("a packet has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	return size, nil
}

// setAudio sets the audio codec, and the frame rate of the video. The result is the size of the data.
//
// Parameters:
//   - format: the number of bits of a sample.
//   - mask: has a bit for each channel.
//   - size: the number of bytes for one channel.
func (x *lxf) setAudio(format, mask uint32, size int) (int, error) {
	const samplesNTSC, samplesPAL = lxfRate * 5005 / 30000, lxfRate / 25
	width := int(format >> 6 & 0x3F)
	x.audio.BitsPerCodedSample = width
	id := map[int]avcodec.ID{16: "pcm_s16le_planar", 20: "pcm_lxf", 24: "pcm_s24le_planar", 32: "pcm_s32le_planar"}[width]
	if width != int(format&0x3F) || id == "" {
		return 0, fmt.Errorf("audio with %d bits in %d bits: %w", format&0x3F, width, avutil.ErrUnsupported)
	}
	x.audio.ID = id
	switch size * 8 / width {
	case samplesNTSC: // This is the audio for five pictures.
		x.video.SetTimeBase(64, 1001, 30000)
	default:
		x.in.Warn("the frame rate is not known, thus the program uses 25")
		fallthrough
	case samplesPAL:
		x.video.SetTimeBase(64, 1, 25)
	}
	channels := bits.OnesCount32(mask)
	if uint64(channels)*uint64(size) > math.MaxInt32 {
		return 0, fmt.Errorf("a packet has %d bytes for each channel: %w", size, avutil.ErrInvalidData)
	}
	return channels * size, nil
}

func (x *lxf) readPacket(p *avcodec.Packet) error {
	const pictureP = 2
	size, err := x.readHeader()
	if err != nil {
		return err
	}
	if x.kind > lxfAudioPart {
		return avformat.ErrAgain
	}
	data, err := x.Bytes(int64(size))
	if err != nil {
		return io.EOF
	}
	p.SetBuffer(nil, data)
	p.Position, p.Stream = -1, int(x.kind)
	if x.kind == lxfVideoPart {
		p.Key, p.DTS = x.format>>22&3 < pictureP, x.frame
		x.frame++
	}
	return nil
}

// These are the values of TiVo files.
const (
	tivoChunk      = 128 * 1024
	tivoMark       = 0xF5467ABD // The mark of a chunk that describes the file.
	tivoVideoMark  = "\x00\x00\x01\xe0"
	tivoAudioMark  = "\x00\x00\x01\xc0"
	tivoAC3Mark    = "\x00\x00\x01\xbd"
	tivoVideoPES   = 16 // The size of the header of a PES packet with video.
	tivoVideoTime  = 9  // The position of the time in this header.
	tivoAC3Packet  = 1536
	tivoVideo      = 0xE0 // The type of a record with video.
	tivoAudio      = 0xC0
	tivoRecordSize = 16
)

// tivoRecord is the header of a record.
type tivoRecord struct {
	size       int
	kind, part byte
}

// tivo reads the recordings of TiVo receivers. There are two series of receivers, and some of them receive the television of DirecTV. The
// audio is different for each of them.
type tivo struct {
	*file
	chunk    [tivoChunk + 32]byte // The program can examine some bytes after the end.
	position int                  // The position in the chunk.
	records  []tivoRecord         // The records that remain in the chunk.

	series    int    // The series of the receiver, or 0.
	audioMark string // The mark of a PES packet with audio.
	header    int    // The size of the header of a PES packet with audio.
	timeAt    int    // The position of the time in this header. It is 0 if the type of the receiver is not known.

	partial   []byte // The first bytes of a header that continues in the next record.
	ac3       int    // The number of bytes of the present AC-3 packet.
	videoTime int64
	audioTime int64
}

func probeTiVo(start audiofile.Head) int {
	for i := 0; i+12 < len(start); i += tivoChunk {
		if start.Number(big, i) == tivoMark && start.Number(big, i+4) == 2 && start.Number(big, i+8) == tivoChunk {
			return avformat.ProbeScoreMax
		}
	}
	return 0
}

func openTiVo(f *file) error {
	const examined = 3 // The number of chunks that the program examines to find the type of the receiver.
	t := &tivo{file: f, videoTime: avutil.NoTimestamp, audioTime: avutil.NoTimestamp}
	for range examined {
		f.Read(t.chunk[:tivoChunk])
		if t.analyze(); t.series != 0 && t.audioMark != "" && t.timeAt != 0 {
			break
		}
	}
	if t.series == 0 || t.audioMark == "" || t.timeAt == 0 {
		return fmt.Errorf("the type of the receiver is not known: %w", avutil.ErrInvalidData)
	}
	f.addVideo(avcodec.MPEG2Video, 0, 0, 1, 90000).Parsing = avformat.ParseRaw
	audio := f.in.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: "ac3"}, avutil.Rational{Num: 1, Den: 90000})
	audio.WrapBits = 64
	if t.audioMark == tivoAudioMark {
		audio.ID, audio.Parsing = "mp2", avformat.ParseRaw
	}
	f.SeekTo(0)
	f.read = t.readPacket
	return nil
}

// parseRecords reads the headers of the records in the chunk.
//
// Parameters:
//   - count: the number of records.
func (t *tivo) parseRecords(count int) []tivoRecord {
	records := make([]tivoRecord, count)
	for i := range records {
		h := t.chunk[4+tivoRecordSize*i:]
		records[i] = tivoRecord{kind: h[3], part: h[2] & 0xF}
		if h[0]&0x80 == 0 { // If the bit is set, the header contains the data, and the size is zero.
			records[i].size = int(h[0])<<12 | int(h[1])<<4 | int(h[2])>>4
		}
	}
	return records
}

// findPES returns the position of a mark in the first bytes of a record, or -1.
//
// Parameters:
//   - data: the record. It must have 8 bytes.
//   - mark: the mark.
func findPES(data []byte, mark string) int { return bytes.Index(data[:8], []byte(mark)) }

// analyze finds the type of the receiver from the types of the records in the chunk.
func (t *tivo) analyze() {
	const leastRecords = 5
	count := int(t.chunk[0])
	if big.Uint32(t.chunk[:]) == tivoMark || count < leastRecords {
		return
	}
	records := t.parseRecords(count)
	found := map[[2]byte]bool{}
	for _, r := range records {
		found[[2]byte{r.part, r.kind}] = true
	}
	if found[[2]byte{6, tivoVideo}] {
		t.series, t.header = 1, 11
	} else if found[[2]byte{0xB, tivoVideo}] {
		t.series, t.header = 2, 16
	}
	if found[[2]byte{9, tivoAudio}] {
		t.audioMark, t.timeAt, t.header = tivoAC3Mark, 9, 14
	} else if found[[2]byte{3, tivoAudio}] {
		t.audioMark = tivoAudioMark
	}
	if t.timeAt != 0 {
		return
	}
	// The position of the time in the packets with MPEG audio shows the type of the receiver.
	data := t.chunk[4:]
	position := tivoRecordSize * count
	for _, r := range records {
		if position+r.size > tivoChunk {
			return
		}
		if r.part == 3 && r.kind == tivoAudio && r.size > 15 {
			if start := findPES(data[position:], tivoAudioMark); start >= 0 {
				if t.timeAt = 6; data[position+start+6]&0x80 != 0 {
					t.timeAt = 9
				}
				return
			}
		}
		position += r.size
	}
}

// readChunk reads the next chunk with records.
func (t *tivo) readChunk() error {
	for {
		if t.EOF() {
			return io.EOF
		}
		n := t.Read(t.chunk[:tivoChunk])
		mark := big.Uint32(t.chunk[:])
		if n < 4 || mark == 0 {
			return io.EOF
		}
		if mark != tivoMark {
			break
		}
	}
	count := int(t.chunk[0])
	if t.chunk[3]&0x80 != 0 {
		count |= int(t.chunk[1]) << 8
	}
	if count == 0 || count*tivoRecordSize >= tivoChunk-4 {
		return io.EOF
	}
	t.records, t.position = t.parseRecords(count), 4+tivoRecordSize*count
	return nil
}

func (t *tivo) readPacket(p *avcodec.Packet) error {
	for !t.EOF() {
		if len(t.records) == 0 {
			if err := t.readChunk(); err != nil {
				return err
			}
		}
		r := t.records[0]
		if t.records = t.records[1:]; r.size <= 0 {
			continue
		}
		if t.position+r.size > tivoChunk {
			return fmt.Errorf("a record is longer than the chunk: %w", avutil.ErrInvalidData)
		}
		if t.EOF() {
			break
		}
		data, time, found := []byte(nil), int64(avutil.NoTimestamp), false
		record := t.chunk[t.position : t.position+r.size]
		t.position += r.size
		switch r.kind {
		case tivoVideo:
			data, time, found = t.takeVideo(r, record)
		case tivoAudio:
			data, time, found = t.takeAudio(r, record)
		}
		if found {
			p.Allocate(len(data))
			copy(p.Data, data)
			p.PTS = time
			if p.Position = -1; r.kind == tivoAudio {
				p.Stream = 1
			}
			return nil
		}
	}
	return io.EOF
}

// takeVideo takes the data of a record with video. The result found is false if the record has no data for a packet.
//
// Parameters:
//   - r: the header of the record.
//   - data: the record.
func (t *tivo) takeVideo(r tivoRecord, data []byte) (rest []byte, time int64, found bool) {
	const continued, noData, captions, sequence = 0x02, 0x06, 0x08, 0x0C
	if r.part != continued && r.part != sequence && r.part != captions && r.size > 7 {
		if start := findPES(data[:8], tivoVideoMark); start >= 0 {
			if r.size < start+tivoVideoTime+5 {
				t.position -= r.size // As in FFmpeg, the next record starts at the same position.
				return nil, 0, false
			}
			t.videoTime = mpegts.ReadTime(data[start+tivoVideoTime:])
			if r.part != noData {
				if r.size < start+tivoVideoPES {
					return nil, 0, false
				}
				data = data[start+tivoVideoPES:]
			}
		}
	}
	switch r.part {
	case noData:
		return nil, 0, false
	case continued:
		return data, avutil.NoTimestamp, true
	case sequence:
		if len(data) >= 6 {
			data[5] |= 0x08
		}
	}
	time, t.videoTime = t.videoTime, avutil.NoTimestamp
	return data, time, true
}

// takeAudio takes the data of a record with audio. The result found is false if the record has no data for a packet.
//
// Parameters:
//   - r: the header of the record.
//   - data: the record.
func (t *tivo) takeAudio(r tivoRecord, data []byte) (rest []byte, time int64, found bool) {
	const continued, withMPEG, onlyMPEG, withAC3 = 0x02, 0x03, 0x04, 0x09
	isTrimmed := t.audioMark == tivoAC3Mark && t.series == 2 // The AC-3 packets have two unused bytes at the end.
	switch r.part {
	case continued:
		if len(t.partial) > 0 {
			need := t.header - len(t.partial)
			t.partial = append(t.partial, data[:min(need, len(data))]...)
			if need >= len(data) {
				return nil, 0, false
			}
			data = data[need:]
			header := append(t.partial, make([]byte, 20)...)
			if start := findPES(header, t.audioMark); start >= 0 {
				t.audioTime = mpegts.ReadTime(header[start+t.timeAt:])
			}
			t.partial = nil
		}
		if isTrimmed {
			if t.ac3+len(data) > tivoAC3Packet {
				data, t.ac3 = data[:len(data)-min(len(data), 2)], 0
			} else {
				t.ac3 += len(data)
			}
		}
		return data, avutil.NoTimestamp, true
	case withMPEG:
		start := findPES(t.padded(data), tivoAudioMark)
		if start == 0 && r.size == tivoRecordSize {
			t.audioTime = mpegts.ReadTime(data[9:])
			return nil, 0, false
		}
		return t.removePES(data, start)
	case onlyMPEG:
		return data, t.audioTime, true
	case withAC3:
		data, time, found = t.removePES(data, findPES(t.padded(data), tivoAC3Mark))
		if found && t.series == 2 {
			if t.ac3 = len(data); len(data) > tivoAC3Packet {
				data, t.ac3 = data[:len(data)-2], 0
			}
		}
		return data, time, found
	}
	return nil, 0, false
}

// padded returns the first bytes of a record, with zeros after its end.
//
// Parameters:
//   - data: the record.
func (t *tivo) padded(data []byte) []byte {
	return append(bytes.Clone(data[:min(len(data), 8)]), make([]byte, 8)...)
}

// removePES removes the header of a PES packet from a record. If the header continues in the next record, the function keeps its first bytes.
//
// Parameters:
//   - data: the record.
//   - start: the position of the header, or -1 if there is none.
func (t *tivo) removePES(data []byte, start int) (rest []byte, time int64, found bool) {
	if start < 0 {
		t.partial = make([]byte, 4)
		return nil, 0, false
	}
	if start+t.header > len(data) {
		t.partial = bytes.Clone(data[min(start, len(data)):])
		return data[:start], avutil.NoTimestamp, start > 0
	}
	t.audioTime = mpegts.ReadTime(append(bytes.Clone(data[start+t.timeAt:]), make([]byte, 5)...))
	return append(data[:start:start], data[start+t.header:]...), t.audioTime, true
}
