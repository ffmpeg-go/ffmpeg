// The videos of old games for DOS
// Copyright Konstantin Shishkov
// Copyright (c) 2006 Gregory Montoir (cyx@users.sourceforge.net)
// Copyright (c) 2007 Anssi Hannula <anssi.hannula@gmail.com>
// Copyright (c) 2006 Aurelien Jacobs <aurel@gnuage.org>
// Copyright (c) 2011 Konstantin Shishkov
// Copyright (c) 2009 Daniel Verkamp <daniel at drv.nu>
// Copyright (C) 2009 Michael Niedermayer <michaelni@gmx.at>
// Copyright (C) 2010 Mohamed Naufal Basheer <naufal11@gmail.com>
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

// Ported to Go from libavformat/sol.c, tiertexseq.c, c93.c, avs.c, bmv.c, tmv.c and yop.c in FFmpeg 9.1.

package oldvideo

import (
	"bytes"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/voc"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "sol", LongName: "Sierra SOL"},
	}, func(start audiofile.Head) int {
		if magic := start.Half(little, 0); start.Has(2, "SOL\x00") && (magic == solOld || magic == 0x0C0D || magic == solMiddle) {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openSOL)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "tiertexseq", LongName: "Tiertex Limited SEQ"},
	}, probeTiertex, openTiertex)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "c93", LongName: "Interplay C93"},
	}, func(start audiofile.Head) int {
		if len(start) < 16 {
			return 0
		}
		index := 1
		for i := 0; i < 16; i += 4 {
			if int(start.Half(little, i)) != index || start[i+2] == 0 || start[i+3] == 0 {
				return 0
			}
			index += int(start[i+2])
		}
		return avformat.ProbeScoreMax
	}, openC93)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "avs", LongName: "Argonaut Games Creature Shock"},
	}, func(start audiofile.Head) int {
		if start.Has(0, "wW\x10\x00") {
			return avformat.ProbeScoreExtension + 5 // An AviSynth script can have the same extension.
		}
		return 0
	}, openArgonaut)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "bmv", LongName: "Discworld II BMV", Extensions: []string{"bmv"}},
	}, nil, openBMV)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "tmv", LongName: "8088flex TMV"}, GenericIndex: true,
	}, probeTMV, openTMV)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "yop", LongName: "Psygnosis YOP", Extensions: []string{"yop"}}, GenericIndex: true,
	}, probeYOP, openYOP)
}

// These are the marks of the versions of SOL files that have their own rules.
const (
	solOld    = 0x0B8D
	solMiddle = 0x0C8D
)

// openSOL reads the header of the audio of a Sierra game.
func openSOL(f *file) error {
	const dpcm, has16Bits, stereo, packetSize = 1, 4, 16, 4096
	magic := f.half()
	if f.Tag() != "SOL\x00" {
		return fmt.Errorf("the file does not have the SOL mark: %w", avutil.ErrInvalidData)
	}
	rate, flags := f.half(), f.Byte()
	f.Skip(4) // The size of the audio.
	channels, id, tag := 1, pcm8, uint32(0)
	if magic != solOld {
		f.Skip(1)
		if flags&stereo != 0 {
			channels = 2
		}
	}
	switch {
	case flags&dpcm != 0:
		// The tag selects between the three types of compression.
		id = "sol_dpcm"
		switch {
		case magic == solOld:
			tag = 1
		case flags&has16Bits != 0:
			tag = 3
		case magic == solMiddle:
			tag = 1
		default:
			tag = 2
		}
	case magic != solOld && flags&has16Bits != 0:
		id = pcm16
	}
	s := f.addAudio(id, rate, channels, 0)
	s.Tag = tag
	f.seek = avformat.NewPCMDemuxer(f.in, s).Seek
	f.read = func(p *avcodec.Packet) error {
		if f.EOF() {
			return io.EOF
		}
		err := f.ReadPacket(p, packetSize)
		p.Corrupt = false
		return err
	}
	return nil
}

// probeTiertex examines the start of a file. The first 256 bytes of all files are zero, and there is no mark.
func probeTiertex(start audiofile.Head) int {
	const zeros = 256
	if len(start) < zeros+2 || !bytes.Equal(start[:zeros], make([]byte, zeros)) || start[zeros] == 0 && start[zeros+1] == 0 {
		return 0
	}
	return avformat.ProbeScoreMax / 4
}

// tiertex reads SEQ files. The file has blocks with a constant size. Each block contains the audio and the palette of one frame,
// and parts of pictures for later frames.
type tiertex struct {
	*file
	parts [30]struct { // The pictures that are not complete.
		data []byte
		size int
	}
	position       int64 // The position of the block.
	frame          int64
	audio, palette int64 // The positions in the block, or zero.
	picture        []byte
	audioIsNext    bool
}

const tiertexRate = 22050

func openTiertex(f *file) error {
	const start, preloaded = 256, 100
	d := &tiertex{file: f}
	f.read = d.readPacket
	f.SeekTo(start)
	for i := range d.parts {
		size := f.half()
		if size == 0 {
			break
		}
		d.parts[i].size = size
	}
	for range preloaded { // These blocks contain only parts of pictures.
		if err := d.readBlock(); err != nil {
			return err
		}
	}
	video := f.addVideo("tiertexseqvideo", 256, 128, 1, 25)
	audio := f.addAudio("pcm_s16be", tiertexRate, 1, 16)
	video.WrapBits, audio.WrapBits, audio.Start = 32, 32, 0
	setBitRate(audio)
	return nil
}

// readBlock reads the header of the next block and its parts of pictures.
func (d *tiertex) readBlock() error {
	const blockSize, none = 6144, 255
	d.position += blockSize
	d.SeekTo(d.position)
	d.audio, d.palette = int64(d.half()), int64(d.half())
	var numbers [4]byte
	d.Read(numbers[:])
	var offsets [4]int
	for i := range offsets {
		offsets[i] = d.half()
	}
	for i := range 3 {
		if offsets[i] == 0 {
			continue
		}
		end := i + 1
		for end < 3 && offsets[end] == 0 {
			end++
		}
		size, number := offsets[end]-offsets[i], int(numbers[i+1])
		if number >= len(d.parts) || size <= 0 || len(d.parts[number].data)+size > d.parts[number].size {
			return fmt.Errorf("a part of picture %d has %d bytes: %w", number, size, avutil.ErrInvalidData)
		}
		d.SeekTo(d.position + int64(offsets[i]))
		data, err := d.exact(int64(size))
		if err != nil {
			return err
		}
		d.parts[number].data = append(d.parts[number].data, data...)
	}
	d.picture = nil
	if number := int(numbers[0]); number != none {
		if number >= len(d.parts) {
			return fmt.Errorf("the picture %d is not known: %w", number, avutil.ErrInvalidData)
		}
		d.picture, d.parts[number].data = d.parts[number].data, nil
	}
	return nil
}

func (d *tiertex) readPacket(p *avcodec.Packet) error {
	const (
		hasPalette, hasPicture = 1, 2
		paletteSize            = 768
		samples                = tiertexRate / 25
	)
	if !d.audioIsNext {
		if err := d.readBlock(); err != nil {
			return err
		}
		if d.palette != 0 || len(d.picture) > 0 {
			data := []byte{0}
			if d.palette != 0 {
				d.SeekTo(d.position + d.palette)
				palette, err := d.exact(paletteSize)
				if err != nil {
					return err
				}
				data = append(data, palette...)
				data[0] |= hasPalette
			}
			if len(d.picture) > 0 {
				data = append(data, d.picture...)
				data[0] |= hasPicture
			}
			p.SetBuffer(nil, data)
			p.PTS, p.Position, d.audioIsNext = d.frame, -1, true
			return nil
		}
	}
	if d.audio == 0 {
		return io.EOF
	}
	d.SeekTo(d.position + d.audio)
	if err := d.ReadPacket(p, 2*samples); err != nil {
		return err
	}
	p.Stream, d.audioIsNext = 1, false
	d.frame++
	return nil
}

// c93 reads the files of the game Cyberia. The file has blocks of up to 32 frames.
type c93 struct {
	*file
	blocks       [512]c93Block
	block, frame int
	offsets      [32]uint32 // The positions of the frames in the block.
	audioIsNext  bool
	audio        *avformat.Stream // Nil before the first audio.
	voice        *voc.Blocks
}

// c93Block is the description of a block.
type c93Block struct {
	position int64
	length   byte
	frames   int
}

func openC93(f *file) error {
	const blockSize = 2048
	c := &c93{file: f, voice: voc.NewBlocks(f.in)}
	f.read = c.readPacket
	frames := int64(0)
	for i := range c.blocks {
		b := c93Block{int64(f.half()) * blockSize, f.Byte(), int(f.Byte())}
		if b.frames > len(c.offsets) {
			return fmt.Errorf("a block has %d frames: %w", b.frames, avutil.ErrInvalidData)
		}
		c.blocks[i] = b
		frames += int64(b.frames)
	}
	f.in.NoHeader = true // The audio stream starts with the first audio.
	s := f.addVideo("c93", 320, 192, 2, 25)
	s.Aspect = avutil.Rational{Num: 5, Den: 6}
	s.Frames, s.Duration, s.Start = frames, frames, 0
	return nil
}

func (c *c93) readPacket(p *avcodec.Packet) error {
	if c.audioIsNext {
		c.frame++
		c.audioIsNext = false
		if c.readAudio(p) {
			return nil
		}
		p.Release()
		p.PTS, p.DTS = avutil.NoTimestamp, avutil.NoTimestamp
	}
	if c.frame >= c.blocks[c.block].frames {
		if c.block+1 == len(c.blocks) || c.blocks[c.block+1].length == 0 {
			return io.EOF
		}
		c.block++
		c.frame = 0
	}
	start := c.blocks[c.block].position
	if c.frame == 0 {
		c.SeekTo(start)
		for i := range c.offsets {
			c.offsets[i] = c.Uint32(little)
		}
	}
	const hasPalette, isFirst, paletteSize = 1, 2, 768
	c.SeekTo(start + int64(c.offsets[c.frame]))
	picture, err := c.exact(int64(c.half()))
	if err != nil {
		return err
	}
	data := append([]byte{0}, picture...)
	if size := c.half(); size != 0 {
		if size != paletteSize {
			return fmt.Errorf("the palette has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		palette, err := c.exact(paletteSize)
		if err != nil {
			return err
		}
		data[0] |= hasPalette
		data = append(data, palette...)
	}
	if c.audioIsNext = true; c.block == 0 && c.frame == 0 {
		data[0] |= isFirst
		p.Key = true
	}
	p.SetBuffer(nil, data)
	p.Position = -1
	return nil
}

// readAudio reads the audio after a picture. The result is false if there is no audio.
//
// Parameters:
//   - p: receives the packet.
func (c *c93) readAudio(p *avcodec.Packet) bool {
	const header, least = 26, 42
	size := c.half()
	if size <= least {
		return false
	}
	if c.audio == nil {
		c.audio = c.in.AddStream(avcodec.Parameters{Type: avcodec.Audio}, avutil.Rational{Num: 1, Den: 90000})
	}
	c.Skip(header)
	if c.voice.ReadPacket(p, c.audio, size-header) != nil || len(p.Data) == 0 {
		return false
	}
	p.Stream, p.Key = c.audio.Index, true
	return true
}

// These are the types of the blocks in the files of the game Creature Shock.
const (
	argonautVideo   = 1
	argonautAudio   = 2
	argonautPalette = 3
)

// argonaut reads the files of the game Creature Shock. Each frame has blocks for the palette, the picture, and the audio.
type argonaut struct {
	*file
	width, height, bits, rate int
	frames                    uint32
	frameLeft, audioLeft      int // The number of bytes in the frame and in the audio block that the program did not read.
	video, audio              *avformat.Stream
	voice                     *voc.Blocks
}

func openArgonaut(f *file) error {
	a := &argonaut{file: f, voice: voc.NewBlocks(f.in)}
	f.read = a.readPacket
	f.in.NoHeader = true
	f.Skip(4)
	a.width, a.height, a.bits, a.rate, a.frames = f.half(), f.half(), f.half(), f.half(), f.Uint32(little)
	if a.width != 318 || a.height != 198 {
		f.in.Warn(fmt.Sprintf("The dimensions are %dx%d. The format permits only 318x198.", a.width, a.height))
	}
	return nil
}

func (a *argonaut) readPacket(p *avcodec.Packet) error {
	const header, mostPalette = 4, 4 + 3*256
	if a.audioLeft > 0 {
		if used, err := a.readAudio(p); err == nil && used > 0 {
			return nil
		}
		p.Release()
		p.PTS, p.DTS = avutil.NoTimestamp, avutil.NoTimestamp
	}
	var palette []byte // The block with the palette for the picture.
	for {
		if a.frameLeft <= 0 {
			if a.half() == 0 {
				return fmt.Errorf("the file has no more frames: %w", avutil.ErrInvalidData)
			}
			a.frameLeft = a.half() - header
		}
		for a.frameLeft > 0 {
			kind, block, size := a.Byte(), a.Byte(), a.half()
			if size < header {
				return fmt.Errorf("a block has %d bytes: %w", size, avutil.ErrInvalidData)
			}
			a.frameLeft -= size
			head := []byte{kind, block, byte(size), byte(size >> 8)}
			switch block {
			case argonautPalette:
				if size-header > mostPalette {
					return fmt.Errorf("the palette has %d bytes: %w", size, avutil.ErrInvalidData)
				}
				data, err := a.exact(int64(size - header))
				if err != nil {
					return err
				}
				palette = append([]byte{0, argonautPalette, byte(size), byte(size >> 8)}, data...)
			case argonautVideo:
				a.addVideoStream()
				if err := a.prefixed(p, append(palette, head...), int64(size-header)); err != nil {
					return err
				}
				p.Stream, p.Key = a.video.Index, kind == 0
				return nil
			case argonautAudio:
				if a.audio == nil {
					a.audio = a.in.AddStream(avcodec.Parameters{Type: avcodec.Audio}, avutil.Rational{Num: 1, Den: 90000})
				}
				a.audioLeft = size - header
				if used, err := a.readAudio(p); err != nil || used != 0 {
					return err
				}
			default:
				a.Skip(int64(size - header))
			}
		}
	}
}

// addVideoStream adds the stream for the pictures when the first picture is there.
func (a *argonaut) addVideoStream() {
	if a.video != nil {
		return
	}
	a.video = a.in.AddStream(avcodec.Parameters{
		Type: avcodec.Video, ID: "avs", Width: a.width, Height: a.height, BitsPerCodedSample: a.bits,
	}, avutil.Rational{Num: 1, Den: 90000})
	a.video.Frames = int64(int32(a.frames))
	a.video.AverageRate = avutil.Rational{Num: a.rate, Den: 1}
	a.video.BaseRate = a.video.AverageRate
}

// readAudio reads a packet from the audio block. The result is the number of bytes that it used.
//
// Parameters:
//   - p: receives the packet.
func (a *argonaut) readAudio(p *avcodec.Packet) (used int, err error) {
	start := a.Tell()
	err = a.voice.ReadPacket(p, a.audio, a.audioLeft)
	used = int(a.Tell() - start)
	a.audioLeft -= used
	p.Stream, p.Key = a.audio.Index, true
	return used, err
}

// openBMV sets the functions for the files of the game Discworld II, which have no header.
func openBMV(f *file) error {
	const rate, blockSamples, blockSize = 22050, 32, 65
	const nothing, end, hasAudio = 0, 1, 0x20
	video := f.addVideo("bmv_video", 640, 429, 1, 12)
	video.PixelFormat = avutil.PixelFormatPAL8
	video.WrapBits, f.addAudio("bmv_audio", rate, 2, 0).WrapBits = 16, 16
	var picture []byte // The packet that contains the last audio. The decoder for the pictures gets it with the audio.
	samples := int64(0)
	f.read = func(p *avcodec.Packet) error {
		if picture == nil {
			kind := byte(nothing)
			for kind == nothing {
				if f.EOF() {
					return io.EOF
				}
				kind = f.Byte()
			}
			if kind == end {
				return io.EOF
			}
			size := int64(f.half()) | int64(f.Byte())<<16
			if size == 0 {
				return fmt.Errorf("a packet has no contents: %w", avutil.ErrInvalidData)
			}
			data, err := f.exact(size)
			if err != nil {
				return err
			}
			next := append([]byte{kind}, data...)
			if kind&hasAudio != 0 {
				blocks := int64(data[0])
				used := blocks*blockSize + 1
				if used >= size {
					return fmt.Errorf("the audio has %d bytes, but the packet has %d bytes: %w", used, size, avutil.ErrInvalidData)
				}
				p.SetBuffer(nil, bytes.Clone(data[:used]))
				p.Stream, p.PTS, p.Duration, p.Position = 1, samples, blocks*blockSamples, -1
				samples += p.Duration
				picture = next
				return nil
			}
			picture = next
		}
		p.SetBuffer(nil, picture)
		p.Position, picture = -1, nil
		return nil
	}
	return nil
}

// probeTMV examines the start of a file.
func probeTMV(start audiofile.Head) int {
	const leastRate, mostFPS = 5000, 120
	if !start.Has(0, "TMAV") || len(start) < 11 || start.Half(little, 4) < leastRate || start.Half(little, 6) < leastRate/mostFPS ||
		start[8] != 0 || start[9] == 0 || start[10] == 0 {
		return 0
	}
	if start[9] == 40 && start[10] == 25 {
		return avformat.ProbeScoreMax
	}
	return avformat.ProbeScoreMax / 4
}

// openTMV reads the header of a file with pictures of text. Each picture has the same size, and audio follows it.
func openTMV(f *file) error {
	const hasPadding, stereo, headerSize, unit = 1, 2, 12, 512
	if f.Tag() != "TMAV" {
		return fmt.Errorf("the file does not have the TMV mark: %w", avutil.ErrInvalidData)
	}
	rate, sound, compression, columns, rows, features := f.half(), f.half(), f.Byte(), int(f.Byte()), int(f.Byte()), f.Byte()
	picture := 2 * columns * rows
	switch {
	case rate == 0 || sound == 0:
		return fmt.Errorf("the sample rate is %d and the audio has %d bytes: %w", rate, sound, avutil.ErrInvalidData)
	case compression != 0:
		return fmt.Errorf("unsupported compression method %d: %w", compression, avutil.ErrInvalidData)
	case picture == 0:
		return fmt.Errorf("the pictures are empty: %w", avutil.ErrInvalidData)
	case features&^(hasPadding|stereo) != 0:
		return fmt.Errorf("unsupported features 0x%02x: %w", features, avutil.ErrInvalidData)
	}
	channels := 1
	if features&stereo != 0 {
		channels = 2
	}
	fps, _ := avutil.Reduce(int64(rate*channels), int64(sound), 0xFFFFFFFF)
	video := f.addVideo("tmv", 8*columns, 8*rows, int64(fps.Den), int64(fps.Num))
	audio := f.addAudio(pcm8, rate, channels, 8)
	audio.BitRate = int64(rate) * 8
	video.PixelFormat = avutil.PixelFormatPAL8
	video.WrapBits, audio.WrapBits = 32, 32
	padding := 0
	if features&hasPadding != 0 {
		padding = -(picture + sound) & (unit - 1)
	}
	video.BitRate = int64(uint32((picture+padding)*fps.Num*8) / uint32(fps.Den))

	stream := 0
	f.read = func(p *avcodec.Packet) error {
		if f.EOF() {
			return io.EOF
		}
		size := picture
		if stream == 1 {
			size = sound
		}
		err := f.ReadPacket(p, size)
		if stream == 1 {
			f.Skip(int64(padding))
		}
		p.Stream, p.Key = stream, true
		stream ^= 1
		return err
	}
	f.seek = func(s *avformat.Stream, time int64, _ avformat.SeekFlags) error {
		if s.Index != 0 {
			return fmt.Errorf("only the pictures have constant positions: %w", avutil.ErrUnsupported)
		}
		if err := f.SeekTo(time*int64(picture+sound+padding) + headerSize); err != nil {
			return err
		}
		stream = 0
		return nil
	}
	return nil
}

// probeYOP examines the start of a file.
func probeYOP(start audiofile.Head) int {
	if !start.Has(0, "YO") || len(start) < 20 {
		return 0
	}
	audio := int(start.Half(little, 18))
	if start[2] < 10 && start[3] < 10 && start[6] != 0 && start[7] != 0 && start[8]&1 == 0 && start[10]&1 == 0 &&
		audio >= yopAudio && audio < int(start[12])*3+4+int(start[7])*yopUnit {
		return avformat.ProbeScoreMax * 3 / 4
	}
	return 0
}

const (
	yopAudio = 920  // The number of bytes of audio for a frame.
	yopUnit  = 2048 // The unit for the size of a frame. It is also the position of the first frame.
)

// yop reads YOP files. Each frame has a palette, audio, and a picture.
type yop struct {
	*file
	frame, sound, palette int             // The numbers of bytes in a frame and in its parts.
	picture               *avcodec.Packet // The picture after the last audio, or nil.
	isOdd                 byte
}

func openYOP(f *file) error {
	y := &yop{file: f}
	f.read, f.seek = y.readPacket, y.seekFrame
	f.addAudio("adpcm_ima_apc", 22050, 1, 0).SetTimeBase(33, 1, 90000)
	f.Skip(6)
	rate := int(f.Byte())
	y.frame = int(f.Byte()) * yopUnit
	s := f.addVideo("yop", f.half(), f.half(), 1, int64(rate))
	s.WrapBits, s.Aspect = 32, avutil.Rational{Num: 1, Den: 2}
	var err error
	if s.Extradata, err = f.exact(8); err != nil {
		return err
	}
	y.palette, y.sound = int(s.Extradata[0])*3+4, int(little.Uint16(s.Extradata[6:]))
	s.BitRate = int64(8 * (y.frame - y.sound) * rate)
	if y.sound < yopAudio || y.sound+y.palette >= y.frame {
		return fmt.Errorf("a frame has %d bytes, but the audio has %d bytes: %w", y.frame, y.sound, avutil.ErrInvalidData)
	}
	f.SeekTo(yopUnit)
	return nil
}

func (y *yop) readPacket(p *avcodec.Packet) error {
	if y.picture != nil {
		*p, y.picture = *y.picture, nil
		p.Data[0] = y.isOdd
		p.Key = true
		y.isOdd ^= 1
		return nil
	}
	position := y.Tell()
	data := make([]byte, y.frame-y.sound)
	if y.Read(data[:y.palette]) < y.palette {
		return io.EOF
	}
	if err := y.ReadPacket(p, yopAudio); err != nil {
		return err
	}
	p.Position = position
	y.Skip(int64(y.sound - len(p.Data)))
	size := y.Read(data[y.palette:])
	if size == 0 {
		return io.EOF
	}
	y.picture = &avcodec.Packet{Stream: 1, PTS: avutil.NoTimestamp, DTS: avutil.NoTimestamp, Position: position}
	y.picture.SetBuffer(nil, data[:y.palette+size])
	return nil
}

// seekFrame goes to the position of a frame. All frames have the same size.
//
// Parameters:
//   - s: the stream.
//   - time: the number of the frame.
func (y *yop) seekFrame(s *avformat.Stream, time int64, _ avformat.SeekFlags) error {
	if s.Index == 0 {
		return fmt.Errorf("only the pictures have constant positions: %w", avutil.ErrUnsupported)
	}
	start, size := y.in.DataStart(), int64(y.frame)
	time = max(0, min((y.Size()-size-start)/size, time))
	if err := y.SeekTo(time*size + start); err != nil {
		return err
	}
	y.picture, y.isOdd = nil, byte(time&1)
	return nil
}
