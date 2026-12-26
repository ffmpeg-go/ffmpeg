// The formats of video recorders for security cameras, and of webcams
// Copyright (c) 2025 Zhao Zhili <quinkblack@foxmail.com>
// Copyright (c) 2019 Swaraj Hota
// Copyright (c) 2026 Zhao Zhili
// Copyright (c) 2009  Nicolas Martin (martinic at iro dot umontreal dot ca)
// Copyright (c) 2014 Paul B Mahol
// Copyright (C) 2008  Ramiro Polla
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

// Ported to Go from libavformat/hxvs.c, libavformat/ifv.c, libavformat/mvrdec.c, libavformat/ncdec.c, libavformat/sdr2.c, and libavformat/msnwc_tcp.c in FFmpeg 9.1.

package oldvideo

import (
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "hxvs", LongName: "HXVF/HXVS IP camera format", Extensions: []string{"264", "265"}},
		GenericIndex: true,
	}, probeHXVS, openHXVS)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "ifv", LongName: "IFV CCTV DVR", Extensions: []string{"ifv"}},
	}, isMark("\x11\xd2\xd3\xab\xba\xa9\xcf\x11\x8e\xe6\x00\xc0\x0c\x20\x53\x65\x44"), openIFV)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mvr", LongName: "MVR CCTV", Extensions: []string{"mvr"}},
	}, probeMVR, openMVR)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "nc", LongName: "NC camera feed", Extensions: []string{"v"}},
	}, probeNC, openNC)
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "sdr2", LongName: "SDR2", Extensions: []string{"sdr2"}},
		GenericIndex: true,
	}, func(start audiofile.Head) int {
		if start.Has(0, "SRA\x01") {
			return avformat.ProbeScoreExtension
		}
		return 0
	}, openSDR2)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "msnwctcp", LongName: "MSN TCP Webcam stream"},
	}, probeWebcam, openWebcam)
}

// addMilliseconds adds a video stream of a camera. Its times are in milliseconds.
//
// Parameters:
//   - id: the codec.
//   - width, height: the dimensions.
//   - bits: the number of bits of the times in the file.
func (f *file) addMilliseconds(id avcodec.ID, width, height, bits int) *avformat.Stream {
	s := f.addVideo(id, width, height, 1, 1000)
	s.SetTimeBase(bits, 1, 1000)
	return s
}

// setDate sets the date of the recording.
//
// Parameters:
//   - date: the date.
func (f *file) setDate(date time.Time) {
	f.in.Metadata.Set("creation_time", avutil.FormatDate(date))
}

// These are the marks of the parts in HXVS files.
const (
	hxvsVideo = "HXVF"
	hxvsAudio = "HXAF"
	hxvsIndex = "HXFI"
)

func probeHXVS(start audiofile.Head) int {
	const header, partHeader = 16, 12
	if !start.Has(0, "HXVS") && !start.Has(0, "HXVT") {
		return 0
	}
	hasVideo, hasAudio := false, false
	for i := header; i < len(start); {
		isVideo, isAudio := start.Has(i, hxvsVideo), start.Has(i, hxvsAudio)
		if start.Has(i, hxvsIndex) {
			if hasVideo && hasAudio {
				return avformat.ProbeScoreMax
			}
			break
		} else if !isVideo && !isAudio {
			return 0
		}
		i += 4
		size := int(partHeader + start.Number(little, i))
		if size > math.MaxInt32-i {
			return 0
		}
		i += size
		hasVideo, hasAudio = hasVideo || isVideo, hasAudio || isAudio
	}
	switch {
	case hasVideo && hasAudio:
		return avformat.ProbeScoreExtension + 10
	case hasVideo:
		return avformat.ProbeScoreExtension + 2
	}
	return 0
}

func openHXVS(f *file) error {
	id := map[string]avcodec.ID{"HXVS": avcodec.H264, "HXVT": avcodec.HEVC}[f.Tag()]
	if id == "" {
		return fmt.Errorf("the mark of the codec is not correct: %w", avutil.ErrInvalidData)
	}
	width, height := f.int32(), f.int32()
	video := f.addMilliseconds(id, width, height, 32)
	video.Parsing = avformat.ParseFull
	audio := f.addAudio("pcm_alaw", 8000, 1, 0)
	audio.SetTimeBase(32, 1, 1000)
	audio.Code = 1
	f.Skip(4)
	if f.Seekable() {
		start := f.Tell()
		if err := f.readHXVSIndex(video); err != nil {
			return err
		}
		if err := f.SeekTo(start); err != nil {
			return err
		}
	}
	f.read = f.readHXVS
	return nil
}

// readHXVSIndex reads the index at the end of a file. It is not an error if there is no index.
//
// Parameters:
//   - s: the video stream.
func (f *file) readHXVSIndex(s *avformat.Stream) error {
	const tableSize, entrySize, header = 200000, 8, 16
	if position := f.Size() - tableSize - header; position < 0 || f.SeekTo(position) != nil || f.Tag() != hxvsIndex {
		return nil
	}
	f.Skip(4)
	s.Duration = int64(f.Uint32(little))
	f.Skip(4)
	previous := uint32(0)
	for i := range tableSize / entrySize {
		position, at := f.Uint32(little), f.Uint32(little)
		if position == 0 {
			break
		}
		if i == 0 {
			// The times in the index are relative to the time of the first frame.
			next := f.Tell()
			f.SeekTo(int64(position))
			if f.Tag() != hxvsVideo {
				return fmt.Errorf("the index does not show a picture: %w", avutil.ErrInvalidData)
			}
			f.Skip(4)
			s.Start = int64(f.Uint32(little))
			f.SeekTo(next)
		} else if at == previous {
			continue // The parameters of the codec have entries of their own.
		}
		previous = at
		if s.Entries.Add(avformat.IndexEntry{Position: int64(position), Time: s.Start + int64(at), Key: true}) < 0 {
			return fmt.Errorf("an entry of the index is not correct: %w", avutil.ErrInvalidData)
		}
	}
	return nil
}

// readHXVS reads a packet of an HXVS file.
//
// Parameters:
//   - p: receives the packet.
func (f *file) readHXVS(p *avcodec.Packet) error {
	position := f.Tell()
	kind := f.Tag()
	if f.EOF() || kind == hxvsIndex {
		return io.EOF
	}
	if kind != hxvsVideo && kind != hxvsAudio {
		return fmt.Errorf("the part %q is not known: %w", kind, avutil.ErrInvalidData)
	}
	size := f.Uint32(little)
	if size < 4 {
		return fmt.Errorf("a part has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	at, isKey, stream := f.Uint32(little), false, 0
	if kind == hxvsVideo {
		isKey = f.Uint32(little) == 1
	} else {
		f.Skip(8)
		size -= 4
		stream = 1
	}
	if err := f.ReadPacket(p, int(int32(size))); err != nil {
		return err
	}
	p.PTS, p.Position, p.Stream, p.Key = int64(at), position, stream, isKey
	return nil
}

// ifv reads IFV files. The index has parts, and each part is before the packets that it shows.
type ifv struct {
	*file
	total, next [2]uint32 // The number of entries in the index, and the number of the next packet, for the pictures and the audio.
	hasAudio    bool
}

func openIFV(f *file) error {
	const videoIndex, audioIndex = 0xF8, 0x14918
	v := &ifv{file: f}
	f.Skip(0x34)
	f.setDate(time.Unix(int64(f.Uint32(little)), 0))
	f.Skip(0x24)
	width, height := f.half(), f.half()
	f.Skip(8)
	if codec := f.Tag(); codec != "H264" {
		f.in.Warn(fmt.Sprintf("the video codec %q is not known", codec))
	}
	f.Skip(0x2C)
	rate := f.int32()
	switch codec := f.Tag(); codec {
	case "GRAW":
		v.hasAudio = true
	case "PCMU":
	default:
		f.in.Warn(fmt.Sprintf("the audio codec %q is not known", codec))
	}
	f.Skip(0x44)
	v.total = [2]uint32{f.Uint32(little), f.Uint32(little)}
	f.addMilliseconds(avcodec.H264, width, height, 32).Start = 0
	if v.hasAudio {
		f.addAudio(pcm16, rate, 1, 0).SetTimeBase(32, 1, 1000)
	}
	f.SeekTo(videoIndex)
	if err := v.readIndex(0); err != nil {
		return err
	}
	if v.hasAudio {
		f.SeekTo(audioIndex)
		if err := v.readIndex(1); err != nil {
			return err
		}
	}
	f.read, f.seek = v.readPacket, v.seekAll
	return nil
}

// readIndex reads a part of the index.
//
// Parameters:
//   - stream: the stream. The function starts at the entry for its next packet.
func (v *ifv) readIndex(stream int) error {
	s := v.in.Streams[stream]
	for range v.total[stream] - v.next[stream] {
		if v.EOF() {
			return io.EOF
		}
		position, size := v.Uint32(little), v.Uint32(little)
		v.Skip(8)
		if s.AddEntry(avformat.IndexEntry{Position: int64(position), Size: int(size), Time: int64(v.Uint32(little))}) < 0 {
			return fmt.Errorf("an entry of the index is not correct: %w", avutil.ErrInvalidData)
		}
		if stream == 0 {
			v.Skip(4)
		}
		v.Skip(4)
	}
	return nil
}

// entry returns the entry for the next packet of a stream, or nil if the index does not have it yet.
//
// Parameters:
//   - stream: the stream.
func (v *ifv) entry(stream int) *avformat.IndexEntry {
	if stream == 1 && !v.hasAudio {
		return nil
	}
	if next := v.next[stream]; next < v.total[stream] && int(next) < len(v.in.Streams[stream].Entries) {
		return &v.in.Streams[stream].Entries[next]
	}
	return nil
}

func (v *ifv) readPacket(p *avcodec.Packet) error {
	video, audio := v.entry(0), v.entry(1)
	if video == nil && audio == nil {
		return v.readParts()
	}
	entry, stream := video, 0
	if video == nil || audio != nil && audio.Time < video.Time {
		entry, stream = audio, 1
	}
	e := *entry
	v.SeekTo(e.Position)
	if err := v.ReadPacket(p, e.Size); err != nil {
		return err
	}
	v.next[stream]++
	p.Stream, p.PTS, p.Position = stream, e.Time, e.Position
	return nil
}

// readParts reads the next parts of the index. As in FFmpeg, the packet is then empty.
func (v *ifv) readParts() error {
	streams, end := 1, int64(16)
	if v.hasAudio {
		streams, end = 2, 12
	}
	v.Skip(28)
	for i := range streams {
		v.next[i] = v.total[i]
		count := uint64(v.total[i]) + uint64(v.Uint32(little))
		if count > math.MaxInt32 {
			return fmt.Errorf("the index has %d entries: %w", count, avutil.ErrInvalidData)
		}
		v.total[i] = uint32(count)
	}
	if v.Skip(end); v.EOF() {
		return io.EOF
	}
	for i := range streams {
		if err := v.readIndex(i); err != nil {
			return err
		}
	}
	return nil
}

// seekAll finds the packets of all streams for a time.
//
// Parameters:
//   - time: the time.
func (v *ifv) seekAll(_ *avformat.Stream, time int64, _ avformat.SeekFlags) error {
	for i, s := range v.in.Streams {
		found := s.Entries.Search(time, avformat.SeekAny)
		if found < 0 {
			v.next = [2]uint32{v.total[0] - 1, v.total[1] - 1}
			return nil
		}
		v.next[i] = uint32(found)
	}
	return nil
}

// These are the sizes in MVR files.
const (
	mvrHeader      = 512
	mvrEntry       = 8
	mvrChunkHeader = 16
)

func probeMVR(start audiofile.Head) int {
	const most = 8192
	width, height := start.Number(little, 4), start.Number(little, 8)
	size, capacity, count := start.Number(little, 0x34), start.Number(little, 0x38), start.Number(little, 0x3C)
	if len(start) < 0x40 || start.Number(little, 0) != 4 || width == 0 || width > most || height == 0 || height > most ||
		capacity == 0 || uint64(capacity)*mvrEntry != uint64(size) || count > capacity {
		return 0
	}
	return avformat.ProbeScoreExtension + 2
}

// mvr reads MVR files. The index has one entry for each chunk.
type mvr struct {
	*file
	stream *avformat.Stream
	next   int
	search bool // The program went to a different position.
}

// openMVR reads the header and the index.
//
// Parameters:
//   - f: the file.
func openMVR(f *file) error {
	invalid := fmt.Errorf("the index is not correct: %w", avutil.ErrInvalidData)
	total := f.Size()
	if total < mvrHeader+mvrEntry {
		return invalid
	}
	f.Skip(4)
	width, height := f.int32(), f.int32()
	s := f.addMilliseconds(avcodec.H264, width, height, 64)
	s.Parsing = avformat.ParseFull
	f.Skip(0x28 - 0x0C)
	f.setDate(time.UnixMilli(int64(f.Uint64(little))))
	s.Duration = int64(f.Uint32(little))
	size := int64(f.Uint32(little))
	f.Skip(4)
	count := int64(f.Uint32(little))
	start := mvrHeader + size
	if size == 0 || start > math.MaxUint32 || size%mvrEntry != 0 || size/mvrEntry < count || f.SeekTo(mvrHeader) != nil || total < start {
		return invalid
	}
	at, position := f.Uint32(little), int64(f.Uint32(little))
	for i := range count {
		nextTime, next := uint32(0), total
		if i+1 < count {
			nextTime, next = f.Uint32(little), int64(f.Uint32(little))
		}
		length := next - position
		if position < start || next > total || length <= mvrChunkHeader || length > math.MaxInt32 ||
			s.AddEntry(avformat.IndexEntry{Position: position, Time: int64(at), Size: int(length), Key: true}) < 0 {
			return invalid
		}
		at, position = nextTime, next
	}
	v := &mvr{file: f, stream: s}
	f.read, f.moved = v.readPacket, func() { v.search = true }
	return nil
}

func (v *mvr) readPacket(p *avcodec.Packet) error {
	if v.search {
		found := v.stream.Entries.Search(v.stream.NextTime(), avformat.SeekBackward)
		if found < 0 {
			return fmt.Errorf("the index does not contain the time: %w", avutil.ErrInvalidData)
		}
		v.next, v.search = found, false
	}
	if v.next >= len(v.stream.Entries) {
		return io.EOF
	}
	e := v.stream.Entries[v.next]
	if v.SeekTo(e.Position+mvrChunkHeader) != nil {
		return io.EOF
	}
	if err := v.ReadPacket(p, e.Size-mvrChunkHeader); err != nil {
		return err
	}
	v.next++
	p.PTS, p.Position = e.Time, e.Position
	return nil
}

const ncMark = 0x1A5 // The mark of a frame of an NC camera.

func probeNC(start audiofile.Head) int {
	if start.Number(big, 0) != ncMark {
		return 0
	}
	size := int(start.Half(little, 5))
	switch {
	case size+20 > len(start):
		return avformat.ProbeScoreMax / 4
	case start.Number(big, 16+size) == ncMark:
		return avformat.ProbeScoreMax
	}
	return 0
}

func openNC(f *file) error {
	f.addVideo(avcodec.MPEG4, 0, 0, 1, 100).Parsing = avformat.ParseFull
	f.read = func(p *avcodec.Packet) error {
		for state := uint32(math.MaxUint32); state != ncMark; {
			if f.EOF() {
				return fmt.Errorf("the file has no more frames: %w", avutil.ErrInvalidData)
			}
			state = state<<8 + uint32(f.Byte())
		}
		f.Skip(1)
		size := f.half()
		if f.Skip(9); size == 0 {
			return avformat.ErrAgain
		}
		if err := f.ReadPacket(p, size); err != nil || len(p.Data) != size {
			return fmt.Errorf("a frame is not complete: %w", avutil.ErrInvalidData)
		}
		return nil
	}
	return nil
}

// sdr2Parameters contains the parameters of the codec. They are not in the file.
const sdr2Parameters = "\x00\x00\x00\x01\x67\x42\x00\x1e\xa6\x80\xb0\x7e\x40\x00\x00\x00\x01\x68\xce\x38\x80\x00\x00\x00"

func openSDR2(f *file) error {
	const first, header, keyFlag = 0xA8, 52, 1 << 12
	f.addAudio(pcm16, 8000, 1, 0).Layout = avutil.ChannelLayout{Channels: 1}
	f.Skip(20)
	rate := int64(f.int32())
	width, height := f.int32(), f.int32()
	f.addVideo(avcodec.H264, width, height, 1, rate).Parsing = avformat.ParseFull
	f.SeekTo(first)
	f.read = func(p *avcodec.Packet) error {
		position := f.Tell()
		flags := f.Uint32(little)
		f.Skip(4)
		size := f.Uint32(little)
		if size <= header {
			return fmt.Errorf("a part has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		f.Skip(6)
		stream := 0
		if f.Uint32(little) != 0 {
			stream = 1
		}
		f.Skip(30)
		var err error
		if length := int(int32(size - header)); position == first {
			err = f.appended(p, []byte(sdr2Parameters), length)
		} else {
			err = f.ReadPacket(p, length)
		}
		if err != nil {
			return err
		}
		p.Stream, p.Position, p.Key = stream, position, flags&keyFlag != 0
		return nil
	}
	return nil
}

const webcamHeader = 24 // The size of the header of a picture. The header starts with this number.

func probeWebcam(start audiofile.Head) int {
	for i := range len(start) - webcamHeader + 1 {
		if start.Half(little, i) != webcamHeader || !start.Has(i+12, "ML20") {
			continue
		}
		if size := [2]uint16{start.Half(little, i+2), start.Half(little, i+4)}; size != [2]uint16{320, 240} && size != [2]uint16{160, 120} {
			continue
		}
		switch {
		case i == 0:
			return avformat.ProbeScoreMax
		case i < 14: // The file starts with the text of the connection.
			return avformat.ProbeScoreMax / 2
		}
		return avformat.ProbeScoreMax / 3
	}
	return 0
}

func openWebcam(f *file) error {
	s := f.addMilliseconds("mimic", 0, 0, 32)
	s.Tag = avformat.MakeTag("ML20")
	// The header can be after a text.
	for f.Byte() != webcamHeader {
		if f.EOF() {
			return errors.New("the file has no pictures")
		}
	}
	f.read = func(p *avcodec.Packet) error {
		f.Skip(5) // The program read the first byte of the header before.
		flags, size := f.Uint16(little), f.Uint32(little)
		f.Skip(8)
		at := int64(f.Uint32(little))
		if size == 0 {
			return fmt.Errorf("a picture has no data: %w", avutil.ErrInvalidData)
		}
		if err := f.ReadPacket(p, int(int32(size))); err != nil {
			return err
		}
		f.Skip(1)
		p.PTS, p.DTS, p.Key = at, at, flags&1 != 0
		return nil
	}
	return nil
}
