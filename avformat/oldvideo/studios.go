// The videos of Amazing Studio, Beam Software, Motion Pixels, LucasArts, and the RL2 format
// Copyright (c) 2006 Cyril Zorin
// Copyright (c) 2007 Konstantin Shishkov
// Copyright (c) 2008 Gregory Montoir
// Copyright (c) 2008 Sascha Sommer
// Copyright (c) 2012 Paul B Mahol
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

// Ported to Go from libavformat/paf.c, siff.c, mvi.c, smush.c and rl2.c in FFmpeg 9.1.

package oldvideo

import (
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "paf", LongName: "Amazing Studio Packed Animation File"},
	}, isMark("Packed Animation File V1.0\n(c) 1992-96 Amazing Studio\x0A\x1A"), openPAF)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "siff", LongName: "Beam Software SIFF", Extensions: []string{"vb", "son"}},
	}, hasForm("SIFF", "VBV1", "SOUN"), openSIFF)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mvi", LongName: "Motion Pixels MVI", Extensions: []string{"mvi"}},
	}, nil, openMVI)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "smush", LongName: "LucasArts Smush"},
	}, func(start audiofile.Head) int {
		return max(hasForm("SANM", "SHDR")(start), hasForm("ANIM", "AHDR")(start))
	}, openSmush)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "rl2", LongName: "RL2"},
	}, hasForm("FORM", "RLV2", "RLV3"), openRL2)
}

// paf reads PAF files. The file has blocks of the same size. The tables tell which blocks change before each frame.
type paf struct {
	*file
	frames  uint32
	block   uint32   // The size of a block.
	first   uint32   // The number of blocks before the first frame.
	counts  []uint32 // The number of blocks before each of the other frames.
	starts  []uint32 // The position of each frame in the video buffer.
	targets []uint32 // The position of each block in a buffer.

	frame, next  uint32 // The numbers of the next frame and the next block.
	video, audio []byte // The buffers.
	sound        []byte // The next audio packet, or nil.
}

func openPAF(f *file) error {
	const most, soundBlock, soundRate = 2048, 512, 22050
	a := &paf{file: f}
	f.read = a.readPacket
	f.Skip(132)
	a.frames = f.Uint32(little)
	delay, width, height := f.int32(), f.int32(), f.int32()
	if delay < 1 {
		return fmt.Errorf("the duration of a frame is %d: %w", delay, avutil.ErrInvalidData)
	}
	f.Skip(4)
	s := f.addVideo("paf_video", width, height, int64(delay), 1000)
	s.Start, s.Frames, s.Duration = 0, int64(a.frames), int64(a.frames)
	f.addAudio("paf_audio", soundRate, 2, 0).Start = 0
	a.block, a.first = f.Uint32(little), f.Uint32(little)
	blocks, start, pictures, sounds := f.Uint32(little), f.Uint32(little), f.Uint32(little), f.Uint32(little)
	const mostEntries = math.MaxInt32 / 4
	if f.EOF() || a.block < 175 || a.block > most || sounds < 2 || sounds > most || pictures < 1 || pictures > most ||
		blocks < 1 || blocks > mostEntries || a.frames < 1 || a.frames > mostEntries || a.first < 1 {
		return fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	}
	a.video, a.audio = make([]byte, pictures*a.block), make([]byte, sounds*a.block)
	f.SeekTo(int64(a.block))
	for _, table := range []struct {
		values *[]uint32
		count  uint32
	}{{&a.counts, a.frames}, {&a.starts, a.frames}, {&a.targets, blocks}} {
		values, err := f.numbers(table.count)
		if err != nil {
			return err
		}
		*table.values = values
		f.Skip(4 * int64(-table.count%soundBlock)) // The size of a table is a multiple of 512 numbers.
	}
	return f.SeekTo(int64(start))
}

func (a *paf) readPacket(p *avcodec.Packet) error {
	const isAudio, isKey = 1 << 31, 0x20
	const soundSamples, soundFrame = 2205, (256 + 2205) * 2
	if a.frame >= a.frames || a.EOF() {
		return io.EOF
	}
	if a.sound != nil {
		p.SetBuffer(nil, a.sound)
		p.Stream, p.Position, p.Duration, p.Key = 1, -1, int64(soundSamples*(len(a.sound)/soundFrame)), true
		a.sound = nil
		return nil
	}
	count := a.first
	if a.frame > 0 {
		count = a.counts[a.frame-1]
	}
	for range count {
		if a.next >= uint32(len(a.targets)) {
			return fmt.Errorf("a frame needs too many blocks: %w", avutil.ErrInvalidData)
		}
		target, buffer := a.targets[a.next], a.video
		position := target &^ isAudio
		if target&isAudio != 0 {
			buffer = a.audio
		}
		if position > uint32(len(buffer))-a.block {
			return fmt.Errorf("the position %d of a block is not correct: %w", position, avutil.ErrInvalidData)
		}
		a.Read(buffer[position:][:a.block])
		if target&isAudio != 0 && position == uint32(len(buffer))-2*a.block {
			a.sound = append([]byte(nil), a.audio...)
		}
		a.next++
	}
	start := a.starts[a.frame]
	if start >= uint32(len(a.video)) {
		return fmt.Errorf("the position %d of a frame is not correct: %w", start, avutil.ErrInvalidData)
	}
	p.SetBuffer(nil, append([]byte(nil), a.video[start:]...))
	p.Position, p.Duration, p.Key = -1, 1, p.Data[0]&isKey != 0
	a.frame++
	return nil
}

// These are the bits that tell which parts a frame of a SIFF file has.
const (
	siffMotion = 0x01
	siffAudio  = 0x04
)

// siff reads the files of Beam Software. A frame has audio and then a picture. Some files have only audio.
type siff struct {
	*file
	frames, frame int
	hasAudio      bool
	atPicture     bool   // The next packet is the picture of the frame.
	flags         uint16 // The parts of the frame.
	motion        []byte // The motion of the complete picture.
	left, sound   uint32 // The sizes of the frame and of its audio.
}

func openSIFF(f *file) error {
	x := &siff{file: f}
	incorrect := fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	f.Skip(8)
	kind, mark, size := f.Tag(), f.Tag(), f.Big32()
	if kind == "VBV1" {
		if mark != "VBHD" || size != 32 || f.half() != 1 {
			return incorrect
		}
		width, height := f.half(), f.half()
		f.Skip(4)
		if x.frames = f.half(); x.frames == 0 {
			return incorrect
		}
		f.Skip(2)
		rate := f.half()
		f.Skip(16)
		s := f.addVideo("vb", width, height, 1, 12)
		s.WrapBits, s.PixelFormat, s.Tag = 16, avutil.PixelFormatPAL8, avformat.MakeTag("VBV1")
		s.Frames, s.Duration = int64(x.frames), int64(x.frames)
		if x.hasAudio = rate > 0; x.hasAudio {
			x.addSound(rate)
		}
		f.read = x.readPacket
	} else {
		if kind != "SOUN" || mark != "SHDR" || size != 8 {
			return incorrect
		}
		f.Skip(4)
		rate, bits := f.half(), f.half()
		x.addSound(rate)
		f.read = func(p *avcodec.Packet) error { return x.readSound(p, rate*(bits>>3)) }
	}
	if f.Tag() != "BODY" {
		return incorrect
	}
	return f.Skip(4)
}

// addSound adds the audio stream.
//
// Parameters:
//   - rate: the sample rate.
func (x *siff) addSound(rate int) {
	s := x.addAudio(pcm8, rate, 1, 8)
	s.Start, s.WrapBits = 0, 16
}

// readSound reads an audio packet.
//
// Parameters:
//   - p: receives the packet.
//   - size: the size of the packet.
func (x *siff) readSound(p *avcodec.Packet, size int) error {
	if err := x.ReadPacket(p, size); err != nil {
		return fmt.Errorf("the file has no more audio: %w", avutil.ErrInvalidData)
	}
	if len(p.Data) == 0 {
		return io.EOF
	}
	p.Duration = int64(len(p.Data))
	return nil
}

func (x *siff) readPacket(p *avcodec.Packet) error {
	incorrect := fmt.Errorf("a frame is not correct: %w", avutil.ErrInvalidData)
	if x.frame >= x.frames {
		return io.EOF
	}
	if !x.atPicture {
		size := x.Uint32(little)
		x.flags = x.Uint16(little)
		if size < 4 || x.flags&siffAudio != 0 && !x.hasAudio {
			return incorrect
		}
		x.left, x.motion, x.sound, x.atPicture = size-4, nil, 0, true
		if x.flags&siffMotion != 0 {
			x.motion = make([]byte, 4)
			x.Read(x.motion)
		}
		if x.flags&siffAudio != 0 {
			x.sound = x.Uint32(little)
			if x.ReadPacket(p, int(int32(x.sound-4))) != nil {
				return incorrect
			}
			p.Stream, p.Duration, p.Key = 1, int64(len(p.Data)), x.frame == 0
			return nil
		}
	}
	used := uint64(x.sound) + uint64(len(x.motion)) + 2
	if uint64(x.left) < used {
		return incorrect
	}
	size := x.limit(int64(uint64(x.left) - used))
	if err := x.prefixed(p, append(little.AppendUint16(nil, x.flags), x.motion...), size); err != nil {
		return err
	}
	p.Key = true
	x.atPicture = false
	x.frame++
	return nil
}

// mvi reads the files of Motion Pixels. The audio packets have different sizes, but their mean size is constant.
type mvi struct {
	*file
	isLarge   bool   // The size of a picture has 3 bytes.
	left      int64  // The number of audio bytes that the file still has.
	size      uint64 // The mean size of an audio packet. The unit is 1/1024 of a byte.
	remainder uint64 // The audio that is not in the packets before. The unit is the same.
	picture   int    // The size of the next picture, or zero if the next packet is audio.
}

const mviFraction = 10 // The number of bits after the binary point.

func openMVI(f *file) error {
	const only, mostPlayer = 7, 213
	m := &mvi{file: f}
	f.read = m.readPacket
	version, extradata := f.Byte(), []byte{f.Byte(), f.Byte()}
	frames, delay, width, height := f.Uint32(little), f.Uint32(little), f.half(), f.half()
	f.Byte()
	rate, audio := f.half(), f.int32()
	f.Byte()
	player := f.Uint32(little)
	f.Uint16(little)
	f.Byte()
	if frames == 0 || audio <= 0 || version != only || player > mostPlayer {
		return fmt.Errorf("the header with the version %d.%d is not correct: %w", version, player, avutil.ErrInvalidData)
	}
	s := f.addAudio(pcm8, rate, 1, 8)
	s.BitRate = 8 * int64(rate)
	s = f.addVideo("motionpixels", width, height, int64(delay), 1_000_000)
	s.AverageRate, s.Extradata = s.TimeBase.Inverse(), extradata
	m.isLarge, m.left = width*height >= 1<<16, int64(audio)
	if m.size = uint64(audio) << mviFraction / uint64(frames); m.size <= 1<<(mviFraction-1) {
		return fmt.Errorf("the audio has only %d bytes: %w", audio, avutil.ErrInvalidData)
	}
	m.remainder = (uint64(rate)*830/m.size - 1) * m.size // The first packet has more audio.
	return nil
}

func (m *mvi) readPacket(p *avcodec.Packet) error {
	if m.picture != 0 {
		size := m.picture
		if err := m.ReadPacket(p, size); err != nil {
			return err
		}
		p.Stream, m.picture = 1, 0
		return nil
	}
	if m.picture = m.half(); m.isLarge {
		m.picture |= int(m.Byte()) << 16
	}
	const half = 1 << (mviFraction - 1)
	total := m.remainder + half
	if m.left == 0 || total > math.MaxUint64-m.size || total+m.size >= math.MaxInt32<<mviFraction {
		return fmt.Errorf("the size of an audio packet is not correct: %w", avutil.ErrInvalidData)
	}
	size := min(int64((total+m.size)>>mviFraction), m.left)
	if size<<mviFraction > math.MaxInt32 {
		return fmt.Errorf("an audio packet has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	if err := m.ReadPacket(p, int(size)); err != nil {
		return err
	}
	m.left -= size
	m.remainder += m.size - uint64(size<<mviFraction)
	return nil
}

// smush reads the files of LucasArts.
type smush struct {
	*file
	isNew bool // The file has the format SANM. The parts of a frame are packets.
	audio int  // The number of the audio stream.
}

func openSmush(f *file) error {
	x := &smush{file: f}
	f.read = x.readPacket
	mark := f.Tag()
	f.Skip(4)
	header, size := f.Tag(), f.Big32()
	var err error
	switch mark + header {
	case "ANIMAHDR":
		err = x.readOldHeader(size)
	case "SANMSHDR":
		x.isNew = true
		err = x.readNewHeader(size)
	default:
		err = fmt.Errorf("the marks %q and %q are not correct: %w", mark, header, avutil.ErrInvalidData)
	}
	return err
}

// addPictures adds the video stream.
//
// Parameters:
//   - width, height: the dimensions. They are zero if the header does not have them.
//   - frames: the number of frames.
//   - rate: the number of frames in one second.
func (x *smush) addPictures(width, height int, frames, rate uint32) *avformat.Stream {
	s := x.addVideo("sanm", width, height, 1, int64(rate))
	s.Start, s.Frames, s.Duration = 0, int64(frames), int64(frames)
	s.AverageRate = s.TimeBase.Inverse()
	return s
}

// readOldHeader reads the header of the format ANIM.
//
// Parameters:
//   - size: the size of the header.
func (x *smush) readOldHeader(size uint32) error {
	const colors, least = 256, 3*256 + 6
	version, frames := x.Uint16(little), uint32(x.Uint16(little))
	if size < least || frames == 0 || version > 1 && size < least+12 {
		return fmt.Errorf("the header has %d bytes and %d frames: %w", size, frames, avutil.ErrInvalidData)
	}
	size -= least
	x.Skip(2)
	extradata := little.AppendUint16(nil, version)
	for range colors {
		extradata = little.AppendUint32(extradata, x.Big24())
	}
	rate := uint32(15)
	if version > 1 {
		if rate = x.Uint32(little); rate < 1 || rate > 70 {
			rate = 12
		}
		x.Skip(8)
		size -= 12
	}
	x.addPictures(0, 0, frames, rate).Extradata = extradata
	return x.Skip(int64(size))
}

// readNewHeader reads the header of the format SANM.
//
// Parameters:
//   - size: the size of the first part of the header.
func (x *smush) readNewHeader(size uint32) error {
	const used, partHeader = 14, 8
	x.Skip(2)
	frames := x.Uint32(little)
	x.Skip(2)
	width, height := x.half(), x.half()
	x.Skip(2)
	x.Skip(int64(size) - used)
	if size < used || frames == 0 || x.Tag() != "FLHD" {
		return fmt.Errorf("the header has %d bytes and %d frames: %w", size, frames, avutil.ErrInvalidData)
	}
	x.addPictures(width, height, frames, 15)
	size = x.Big32()
	read := uint32(0)
	for read+partHeader < size && x.audio == 0 {
		if x.EOF() {
			return io.EOF
		}
		mark, part := x.Tag(), x.Big32()
		switch mark {
		case "Wave":
			rate, channels := x.Uint32(little), x.Uint32(little)
			if rate == 0 || channels == 0 {
				return fmt.Errorf("the audio has %d Hz and %d channels: %w", rate, channels, avutil.ErrInvalidData)
			}
			s := x.addAudio("adpcm_vima", int(int32(rate)), 1, 0)
			s.Start, s.Layout = 0, avutil.ChannelLayout{Channels: int(int32(channels))}
			x.audio = s.Index
			x.Skip(int64(part - 8))
		case "Bl16", "ANNO":
			x.Skip(int64(part))
		default:
			return fmt.Errorf("the part %q of the header is not known: %w", mark, avutil.ErrInvalidData)
		}
		read += partHeader + part
	}
	return x.Skip(int64(size - read))
}

func (x *smush) readPacket(p *avcodec.Packet) error {
	const least, isLonger = 13, 0xFFFFFFFF
	for !x.EOF() {
		mark, size := x.Tag(), x.Big32()
		switch {
		case mark == "FRME" && !x.isNew:
			return x.ReadPacket(p, int(int32(size)))
		case mark == "Bl16":
			err := x.ReadPacket(p, int(int32(size)))
			p.Duration = 1
			return err
		case mark == "Wave":
			if size >= least {
				x.ReadPacket(p, int(int32(size)))
			}
			if len(p.Data) < least {
				return fmt.Errorf("an audio packet is not complete: %w", avutil.ErrInvalidData)
			}
			samples := big.Uint32(p.Data)
			if samples == isLonger {
				samples = big.Uint32(p.Data[8:])
			}
			p.Stream, p.Key, p.Duration = x.audio, true, int64(samples)
			return nil
		case mark == "FRME": // The next chunks are the parts of the frame.
		default:
			x.Skip(int64(size))
		}
	}
	return io.EOF
}

func openRL2(f *file) error {
	const usual, mostChannels = 6 + 3*256, 42 // The usual extradata has the first color, the last color, and the palette.
	f.Skip(4)
	background, mark := f.Uint32(little), f.Tag()
	f.Skip(4)
	frames := f.Uint32(little)
	if background > math.MaxInt32/2 || frames > math.MaxInt32/4 {
		return fmt.Errorf("the file has %d frames and a background of %d bytes: %w", frames, background, avutil.ErrInvalidData)
	}
	f.Skip(2)
	hasAudio, rate, channels, samples := f.half() != 0, f.half(), f.half(), f.half()
	num, den := 1103, 11025 // The duration of a frame if there is no audio.
	if hasAudio {
		num, den = samples, rate
	}
	video := f.addVideo("rl2", 320, 200, int64(num), int64(den))
	video.WrapBits = 32
	size := int64(usual)
	if mark == "RLV3" {
		size += int64(background)
	}
	var err error
	if video.Extradata, err = f.exact(size); err != nil {
		return err
	}
	var audio *avformat.Stream
	if hasAudio {
		if channels == 0 || channels > mostChannels {
			return fmt.Errorf("the audio has %d channels: %w", channels, avutil.ErrInvalidData)
		}
		audio = f.addAudio(pcm8, rate, 1, 8)
		audio.Layout, audio.Tag, audio.WrapBits = avutil.ChannelLayout{Channels: channels}, 1, 32
		setBitRate(audio)
	}
	table, err := f.numbers(3 * frames)
	if err != nil {
		return err
	}
	sizes, positions, sounds := table[:frames], table[frames:2*frames], table[2*frames:]
	time := uint32(0)
	for i := range frames {
		size, position, sound := int32(sizes[i]), int64(positions[i]), int32(sounds[i]&0xFFFF)
		if size < 0 || sound > size {
			return fmt.Errorf("the index is not correct: %w", avutil.ErrInvalidData)
		}
		if hasAudio && sound > 0 {
			audio.AddEntry(avformat.IndexEntry{Position: position, Time: int64(time), Size: int(sound), Key: true})
			time += uint32(sound) / uint32(channels)
		}
		video.AddEntry(avformat.IndexEntry{Position: position + int64(sound), Time: int64(i), Size: int(size - sound), Key: true})
	}
	f.readIndexed()
	return nil
}
