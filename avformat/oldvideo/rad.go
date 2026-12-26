// Bink and Smacker files
// Copyright (c) 2006 Konstantin Shishkov
// Copyright (c) 2008-2010 Peter Ross (pross@xvid.org)
// Copyright (c) 2009 Daniel Verkamp (daniel@drv.nu)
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

// Ported to Go from libavformat/bink.c and libavformat/smacker.c in FFmpeg 9.1.

package oldvideo

import (
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "bink", LongName: "Bink"}, ShowCodes: true,
	}, probeBink, openBink)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "smk", LongName: "Smacker"},
	}, probeSmacker, openSmacker)
}

const (
	smushBlock = 512 // The size of each block before a Bink file that is inside a SMUSH file.
	smushMark  = "SMUS"
)

func probeBink(start audiofile.Head) int {
	const mostWidth, mostHeight = 7680, 4800
	within := func(value, most uint32) bool { return value > 0 && value <= most }
	for b := start; ; b = b[smushBlock:] {
		if len(b) >= 4 && (string(b[:3]) == "BIK" && strings.IndexByte("bfghik", b[3]) >= 0 ||
			string(b[:3]) == "KB2" && strings.IndexByte("adfghijk", b[3]) >= 0) &&
			b.Number(little, 8) > 0 && within(b.Number(little, 20), mostWidth) && within(b.Number(little, 24), mostHeight) &&
			b.Number(little, 28) > 0 && b.Number(little, 32) > 0 {
			return avformat.ProbeScoreMax
		}
		if !start.Has(0, smushMark) || len(b) <= smushBlock+32 {
			return 0
		}
	}
}

// bink reads Bink files. A frame has one part for each audio track, and then the picture.
type bink struct {
	*file
	video *avformat.Stream
	audio []*avformat.Stream
	start int64 // The position of the first frame.

	frame int64   // The number of the frame.
	track int     // The next audio track, or a negative number before the start of a frame.
	left  int64   // The number of bytes that the frame still has.
	key   bool    // The frame is a key frame.
	times []int64 // The time of the next packet of each audio track.
}

func openBink(f *file) error {
	const mostFrames, mostTracks = 1_000_000, 256
	b := &bink{file: f, track: -1}
	f.read, f.seek = b.readPacket, b.rewind

	mark, before := f.Tag(), int64(0)
	if mark == smushMark {
		for f.EOF() || mark[:3] != "BIK" {
			if f.EOF() {
				return fmt.Errorf("the SMUSH file does not contain a Bink file: %w", avutil.ErrInvalidData)
			}
			before += smushBlock
			f.Skip(smushBlock - 4)
			mark = f.Tag()
		}
	}
	size := f.Uint32(little) + 8
	frames := int64(f.Uint32(little))
	if frames > mostFrames {
		return fmt.Errorf("the file has %d frames: %w", frames, avutil.ErrInvalidData)
	}
	if f.Uint32(little) > size {
		return fmt.Errorf("the largest frame is larger than the file: %w", avutil.ErrInvalidData)
	}
	f.Skip(4)
	width, height := f.int32(), f.int32()
	rate, scale := int64(f.Uint32(little)), int64(f.Uint32(little))
	if rate == 0 || scale == 0 {
		return fmt.Errorf("the frame rate %d/%d is not correct: %w", rate, scale, avutil.ErrInvalidData)
	}
	b.video = f.addVideo("binkvideo", width, height, scale, rate)
	b.video.Tag, b.video.Duration = avformat.MakeTag(mark), frames
	b.video.AverageRate = b.video.TimeBase.Inverse()
	second := mark[:3] == "KB2"
	if second {
		f.in.Warn("Bink 2 video is not implemented")
		b.video.ID = avcodec.None
	}
	var err error
	if b.video.Extradata, err = f.Bytes(4); err != nil {
		return err
	}
	tracks := f.Uint32(little)
	if tracks > mostTracks {
		return fmt.Errorf("the file has %d audio tracks: %w", tracks, avutil.ErrInvalidData)
	}
	if mark[3] == 'k' || second && (mark[3] == 'i' || mark[3] == 'j') {
		f.Skip(4)
	}
	b.addTracks(int(tracks), mark)
	if err := b.readIndex(frames, size); err != nil {
		return err
	}
	if b.start = f.Tell() + 4; frames > 0 {
		b.start = b.video.Entries[0].Position + before
	}
	f.SeekTo(b.start)
	return nil
}

// addTracks reads the descriptions of the audio tracks.
//
// Parameters:
//   - count: the number of tracks.
//   - mark: the mark of the file. The decoder needs it.
func (b *bink) addTracks(count int, mark string) {
	const isStereo, usesDCT = 0x2000, 0x1000
	f := b.file
	b.times = make([]int64, count)
	f.Skip(4 * int64(count)) // The largest size of the decoded audio.
	for range count {
		rate, flags := f.half(), f.half()
		id, channels := avcodec.ID("binkaudio_rdft"), 1
		if flags&usesDCT != 0 {
			id = "binkaudio_dct"
		}
		if flags&isStereo != 0 {
			channels = 2
		}
		s := f.addAudio(id, rate, channels, 0)
		s.Extradata = []byte(mark)
		b.audio = append(b.audio, s)
	}
	for _, s := range b.audio {
		s.Code = f.int32()
	}
}

// readIndex reads the positions of the frames. The lowest bit of a position tells that the frame is a key frame.
//
// Parameters:
//   - frames: the number of frames.
//   - size: the size of the file, which is the end of the last frame.
func (b *bink) readIndex(frames int64, size uint32) error {
	next := b.Uint32(little)
	for i := range frames {
		position := next &^ 1
		key := i == 0 || next&1 != 0
		if i == frames-1 {
			next = size &^ 1
		} else {
			next = b.Uint32(little)
		}
		if next&^1 <= position {
			return fmt.Errorf("the index is not correct: %w", avutil.ErrInvalidData)
		}
		b.video.AddEntry(avformat.IndexEntry{Position: int64(position), Time: i, Size: int(next&^1 - position), Key: key})
	}
	return nil
}

func (b *bink) readPacket(p *avcodec.Packet) error {
	if b.track < 0 {
		if b.frame >= b.video.Duration {
			return io.EOF
		}
		found := b.video.Entries.Search(b.frame, avformat.SeekAny)
		if found < 0 {
			return fmt.Errorf("frame %d is not in the index: %w", b.frame, avutil.ErrInvalidData)
		}
		e := b.video.Entries[found]
		b.left, b.key, b.track = int64(e.Size), e.Key, 0
	}
	for b.track < len(b.audio) {
		size := int64(b.Uint32(little))
		if size+4 > b.left {
			return fmt.Errorf("the audio of frame %d has %d bytes, but the frame has only %d: %w", b.frame, size, b.left, avutil.ErrInvalidData)
		}
		b.left -= size + 4
		track := b.track
		b.track++
		if size < 4 {
			b.Skip(size)
			continue
		}
		if err := b.ReadPacket(p, int(size)); err != nil {
			return err
		}
		s := b.audio[track]
		p.Stream, p.PTS = s.Index, b.times[track]
		if len(p.Data) >= 4 { // The packet starts with the number of bytes of the decoded audio.
			b.times[track] += int64(little.Uint32(p.Data)) / int64(2*s.Layout.Channels)
		}
		return nil
	}
	if err := b.ReadPacket(p, int(b.left)); err != nil {
		return err
	}
	p.Stream, p.PTS, p.Key = 0, b.frame, b.key
	b.frame++
	b.track = -1
	return nil
}

// rewind goes to the first frame, because the times of the audio are not known for other frames.
func (b *bink) rewind(*avformat.Stream, int64, avformat.SeekFlags) error {
	if !b.Seekable() || len(b.video.Entries) == 0 {
		return avutil.ErrUnsupported
	}
	if err := b.SeekTo(b.start); err != nil {
		return err
	}
	b.frame, b.track = 0, -1
	clear(b.times)
	return nil
}

func probeSmacker(start audiofile.Head) int {
	const most = 32768
	if !start.Has(0, "SMK2") && !start.Has(0, "SMK4") {
		return 0
	}
	if start.Number(little, 4) > most || start.Number(little, 8) > most {
		return avformat.ProbeScoreMax / 4
	}
	return avformat.ProbeScoreMax
}

// smackerLevels lists the 64 values of a color in a Smacker file.
var smackerLevels = [64]byte{
	0x00, 0x04, 0x08, 0x0C, 0x10, 0x14, 0x18, 0x1C, 0x20, 0x24, 0x28, 0x2C, 0x30, 0x34, 0x38, 0x3C,
	0x41, 0x45, 0x49, 0x4D, 0x51, 0x55, 0x59, 0x5D, 0x61, 0x65, 0x69, 0x6D, 0x71, 0x75, 0x79, 0x7D,
	0x82, 0x86, 0x8A, 0x8E, 0x92, 0x96, 0x9A, 0x9E, 0xA2, 0xA6, 0xAA, 0xAE, 0xB2, 0xB6, 0xBA, 0xBE,
	0xC3, 0xC7, 0xCB, 0xCF, 0xD3, 0xD7, 0xDB, 0xDF, 0xE3, 0xE7, 0xEB, 0xEF, 0xF3, 0xF7, 0xFB, 0xFF,
}

const smackerTracks = 7 // The number of audio tracks that a Smacker file can have.

// smacker reads Smacker files. A frame has the changes of the palette, the audio, and then the picture.
type smacker struct {
	*file
	sizes  []uint32 // The size of each frame. The lowest bit tells that the frame is a key frame.
	flags  []byte   // The contents of each frame: the palette is the lowest bit, and the audio tracks are the other bits.
	tracks [smackerTracks]smackerTrack

	frame      int
	nextTrack  int   // The next audio track, or zero at the start of a frame.
	left       int64 // The number of bytes that the frame still has.
	nextFrame  int64 // The position of the next frame.
	palette    [768]byte
	newPalette bool
}

// smackerTrack is an audio track of a Smacker file.
type smackerTrack struct {
	stream     *avformat.Stream // It is nil if the header does not describe the track.
	hasLength  bool             // Each packet starts with its number of decoded bytes.
	nextPacket int64            // The time of the next packet.
}

func openSmacker(f *file) error {
	const (
		hasRing                 = 1 << 0 // There is one more frame, which goes back to the first frame.
		interlaced, doubled     = 1 << 1, 1 << 2
		mostFrames, microsecond = 0xFFFFFF, 10 // The time base is 10 microseconds.
		treesSize               = 16           // The number of bytes with the sizes of the trees.
	)
	k := &smacker{file: f}
	f.read, f.seek = k.readPacket, k.seekFrame

	mark := f.Tag()
	if mark != "SMK2" && mark != "SMK4" {
		return fmt.Errorf("the file does not have the mark of Smacker: %w", avutil.ErrInvalidData)
	}
	width, height := f.int32(), f.int32()
	frames, duration, flags := f.Uint32(little), int64(f.int32()), f.Uint32(little)
	if duration > math.MaxInt32/100 || duration == math.MinInt32 {
		return fmt.Errorf("the duration %d of a frame is not correct: %w", duration, avutil.ErrInvalidData)
	}
	if flags&hasRing != 0 {
		frames++
	}
	if frames > mostFrames {
		return fmt.Errorf("the file has %d frames: %w", frames, avutil.ErrInvalidData)
	}
	f.Skip(28) // The largest size of the audio of each track.
	trees := f.Uint32(little)
	if trees >= math.MaxUint32/4 {
		return fmt.Errorf("the trees have %d bytes: %w", trees, avutil.ErrInvalidData)
	}
	if duration < 0 {
		duration = -duration // The unit is 10 microseconds.
	} else {
		duration *= 100 // The unit is one millisecond.
	}
	s := f.addVideo("smackvideo", width, height, duration, 1_000_000/microsecond)
	s.WrapBits, s.Duration, s.Tag, s.PixelFormat = 33, int64(frames), avformat.MakeTag(mark), avutil.PixelFormatPAL8
	if s.Aspect = (avutil.Rational{Num: 1, Den: 1}); flags&(interlaced|doubled) != 0 {
		s.Aspect.Den = 2
	}
	var err error
	if s.Extradata, err = f.exact(treesSize); err != nil {
		return err
	}
	for i := range k.tracks {
		rate := f.Uint16(little)
		k.addTrack(&k.tracks[i], int(f.Byte())<<16|int(rate), f.Byte())
	}
	f.Skip(4)

	position := int64(0)
	for i := range int(frames) {
		size := f.Uint32(little)
		if f.EOF() {
			return fmt.Errorf("the list of frames is not complete: %w", avutil.ErrInvalidData)
		}
		k.sizes = append(k.sizes, size)
		s.AddEntry(avformat.IndexEntry{Position: position, Time: int64(i), Size: int(size), Key: i == 0 || size&1 != 0})
		position += int64(size)
	}
	if k.flags, err = f.exact(int64(frames)); err != nil {
		return err
	}
	data, err := f.exact(int64(trees))
	s.Extradata = append(s.Extradata, data...)
	return err
}

// addTrack adds the stream of an audio track if the track has a sample rate.
//
// Parameters:
//   - t: receives the results.
//   - rate: the sample rate.
//   - flags: the format of the track.
func (k *smacker) addTrack(t *smackerTrack, rate int, flags byte) {
	const packed, has16Bits, stereo, binkRDFT, binkDCT = 0x80, 0x20, 0x10, 0x08, 0x04
	if rate == 0 {
		return
	}
	id, tag, channels, bits := pcm8, uint32(0), 1, 8
	if flags&stereo != 0 {
		channels = 2
	}
	if flags&has16Bits != 0 {
		bits = 16
	}
	switch {
	case flags&binkRDFT != 0:
		id = "binkaudio_rdft"
	case flags&binkDCT != 0:
		id = "binkaudio_dct"
	case flags&packed != 0:
		id, tag = "smackaudio", avformat.MakeTag("SMKA")
	case bits == 16:
		id = pcm16
	}
	t.hasLength = id != pcm16
	t.stream = k.addAudio(id, rate, channels, bits)
	t.stream.Tag = tag
	t.stream.SetTimeBase(64, 1, int64(rate*channels*bits/8)) // The unit is one decoded byte.
}

func (k *smacker) readPacket(p *avcodec.Packet) error {
	if k.EOF() || k.frame >= len(k.sizes) {
		return io.EOF
	}
	err := k.readPart(p)
	if err != nil { // Continue with the next frame.
		k.SeekTo(k.nextFrame)
		k.nextTrack = 0
		k.frame++
	}
	return err
}

// readPart reads the next packet of a frame.
//
// Parameters:
//   - p: receives the packet.
func (k *smacker) readPart(p *avcodec.Packet) error {
	const isKey = 2 // A flag for the decoder.
	flags := k.flags[k.frame]
	if k.nextTrack == 0 {
		k.left = int64(k.sizes[k.frame] &^ 3)
		k.nextFrame = k.Tell() + k.left
		if flags&1 != 0 {
			if err := k.readPalette(); err != nil {
				return err
			}
		}
	}
	for i := k.nextTrack; i < smackerTracks; i++ {
		if flags>>(i+1)&1 == 0 {
			continue
		}
		if found, err := k.readAudio(p, &k.tracks[i]); found || err != nil {
			k.nextTrack = i + 1
			return err
		}
	}
	video := k.in.Streams[0]
	if video.Discard >= avcodec.DiscardAll {
		return avformat.ErrAgain
	}
	head := make([]byte, 1, 1+len(k.palette))
	if k.newPalette {
		head[0] = 1
	}
	key := k.sizes[k.frame]&1 != 0 || k.frame == 0
	if key {
		head[0] |= isKey
	}
	if err := k.prefixed(p, append(head, k.palette[:]...), k.left); err != nil {
		return err
	}
	p.Stream, p.PTS, p.Duration, p.Key = 0, int64(k.frame), 1, key
	k.nextTrack, k.newPalette = 0, false
	k.frame++
	return nil
}

// readAudio reads the packet of an audio track. The first result is false if the program does not use the track.
//
// Parameters:
//   - p: receives the packet.
//   - t: the track.
func (k *smacker) readAudio(p *avcodec.Packet, t *smackerTrack) (found bool, err error) {
	size, least := int64(k.Uint32(little)), int64(4)
	if t.hasLength {
		least = 8
	}
	if size < least || size > math.MaxInt32 || size > k.left {
		return false, fmt.Errorf("the audio of a frame has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	k.left -= size
	size -= 4
	if t.stream == nil || t.stream.Discard >= avcodec.DiscardAll {
		if t.hasLength {
			t.nextPacket += int64(k.Uint32(little))
			size -= 4
		} else {
			t.nextPacket += size
		}
		k.Skip(size)
		return false, nil
	}
	if err := k.ReadPacket(p, int(size)); err != nil {
		return false, err
	}
	if len(p.Data) != int(size) {
		p.Release()
		return false, fmt.Errorf("the audio is not complete: %w", avutil.ErrInvalidData)
	}
	p.Stream, p.PTS, p.Duration = t.stream.Index, t.nextPacket, size
	if t.hasLength {
		p.Duration = int64(little.Uint32(p.Data))
	}
	t.nextPacket += p.Duration
	return true, nil
}

// readPalette reads the changes of the palette. Each change skips colors, copies old colors or gives a new color.
func (k *smacker) readPalette() error {
	const colors = 256
	old := k.palette
	size := int64(k.Byte()) * 4
	if size > k.left {
		return fmt.Errorf("the palette has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	k.left -= size
	end := k.Tell() + size - 1
	for i := 0; i < colors; {
		switch code := int(k.Byte()); {
		case code&0x80 != 0:
			i += code&0x7F + 1
		case code&0x40 != 0:
			from, count := int(k.Byte()), code&0x3F+1
			if from+count > colors {
				return fmt.Errorf("the palette has more than 256 colors: %w", avutil.ErrInvalidData)
			}
			count = min(count, colors-i)
			copy(k.palette[3*i:], old[3*from:3*(from+count)])
			i += count
		default:
			k.palette[3*i] = smackerLevels[code]
			k.palette[3*i+1] = smackerLevels[k.Byte()&0x3F]
			k.palette[3*i+2] = smackerLevels[k.Byte()&0x3F]
			i++
		}
	}
	k.SeekTo(end)
	k.newPalette = true
	return nil
}

func (k *smacker) seekFrame(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	if !k.Seekable() || time < 0 || time >= int64(len(k.sizes)) {
		return avutil.ErrUnsupported
	}
	i := s.Entries.Search(time, flags)
	if i < 0 {
		return avutil.ErrUnsupported
	}
	if err := k.SeekTo(k.in.DataStart() + s.Entries[i].Position); err != nil {
		return err
	}
	k.frame, k.nextTrack, k.newPalette = i, 0, false
	clear(k.palette[:])
	for i := range k.tracks {
		k.tracks[i].nextPacket = 0
	}
	return nil
}
