// The videos of the games Chronomaster and Future Wars, of Cryo and of Gremlin
// Copyright (c) 2006 Gregory Montoir
// Copyright (c) 2011 Konstantin Shishkov
// Copyright (c) 2015 David Kment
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

// Ported to Go from libavformat/dfa.c, dsicin.c, hnm.c and gdv.c in FFmpeg 9.1.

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
		Descriptor: avformat.Descriptor{Name: "dfa", LongName: "Chronomaster DFA"}, GenericIndex: true,
	}, func(start audiofile.Head) int {
		const usualHeader = 0x80
		switch {
		case !start.Has(0, "DFIA"):
			return 0
		case start.Number(little, 16) != usualHeader:
			return avformat.ProbeScoreMax / 4
		}
		return avformat.ProbeScoreMax
	}, openDFA)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "dsicin", LongName: "Delphine Software International CIN"},
	}, func(start audiofile.Head) int {
		if start.Number(little, 0) == delphineMark && start.Has(12, delphineAudio) {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openCIN)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "hnm", LongName: "Cryo HNM v4"},
		NoByteSeek: true, NoBinarySearch: true, NoGenericSeek: true,
	}, isMark("HNM4"), openHNM)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "gdv", LongName: "Gremlin Digital Video"},
	}, isMark("\x94\x19\x11\x29"), openGDV)
}

func openDFA(f *file) error {
	const padding = 112
	if f.Tag() != "DFIA" {
		return fmt.Errorf("the file does not have the DFA mark: %w", avutil.ErrInvalidData)
	}
	version, frames := f.half(), f.half()
	width, height, delay := f.half(), f.half(), int64(f.Uint32(little))
	if delay == 0 {
		f.in.Warn("the file has no frame rate. The program uses 10")
		delay = 100
	}
	s := f.addVideo("dfa", width, height, delay, 1000)
	s.WrapBits, s.Duration, s.Extradata = 24, int64(frames), little.AppendUint16(nil, uint16(version))
	if version == 0x100 {
		s.Aspect = avutil.Rational{Num: 2, Den: 1}
	}
	f.read = f.readDFA
	return f.Skip(padding)
}

// readDFA reads the chunks of one frame.
//
// Parameters:
//   - p: receives the chunks.
func (f *file) readDFA(p *avcodec.Packet) error {
	const header = 12
	if f.EOF() {
		return io.EOF
	}
	if f.ReadPacket(p, header); len(p.Data) != header {
		return fmt.Errorf("the header of a chunk is not complete: %w", avutil.ErrInvalidData)
	}
	for first := true; !f.EOF(); first = false {
		if !first {
			if err := f.AppendPacket(p, header); err != nil {
				return err
			}
		}
		chunk := p.Data[len(p.Data)-header:]
		size := little.Uint32(chunk[4:])
		if size > math.MaxInt32-4 {
			return fmt.Errorf("a chunk has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		if string(chunk[:4]) == "EOFR" {
			f.Skip(int64(size))
			return nil
		}
		if err := f.AppendPacket(p, int(size)); err != nil {
			return err
		}
	}
	return nil
}

const (
	delphineMark      = 0x55AA0000
	delphineFrameMark = 0xAA55AA55
	delphineRate      = 22050
	delphineAudio     = "\x22\x56\x00\x00\x10\x00" // 22050 Hz, 16 bits, and mono.
)

// delphine reads the CIN files of Delphine Software. A frame has a picture and then audio.
type delphine struct {
	*file
	frame, samples int64 // The times of the next packets.
	audio          int   // The size of the next audio packet, or zero if the next packet is a picture.
}

func openCIN(f *file) error {
	c := &delphine{file: f}
	f.read = c.readPacket
	mark := f.Uint32(little)
	f.Skip(4)
	width, height := f.half(), f.half()
	audio, err := f.exact(int64(len(delphineAudio)))
	if f.half(); err != nil || mark != delphineMark || string(audio) != delphineAudio {
		return fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	}
	f.addVideo("dsicinvideo", width, height, 1, 12).WrapBits = 32
	s := f.addAudio("dsicinaudio", delphineRate, 1, 8)
	s.WrapBits, s.BitRate = 32, 8*delphineRate
	return nil
}

func (c *delphine) readPacket(p *avcodec.Packet) error {
	if c.audio > 0 {
		if err := c.ReadPacket(p, c.audio); err != nil {
			return err
		}
		p.Stream, p.PTS, p.Duration = 1, c.samples, int64(c.audio)
		if c.samples == 0 {
			p.Duration-- // The first byte is not a sample.
		}
		c.samples += p.Duration
		c.audio = 0
		return nil
	}
	const header = 16
	h, err := c.exact(header)
	if err != nil {
		return err
	}
	colors, picture, audio := int(int16(little.Uint16(h[2:]))), int32(little.Uint32(h[4:])), int32(little.Uint32(h[8:]))
	if little.Uint32(h[12:]) != delphineFrameMark || picture < 0 || audio < 0 {
		return fmt.Errorf("the header of a frame is not correct: %w", avutil.ErrInvalidData)
	}
	paletteType := 0 // A color has 3 bytes.
	if colors < 0 {
		paletteType, colors = 1, -colors // A color also has a number.
	}
	size := int64((paletteType+3)*colors) + int64(picture)
	if size > math.MaxInt32-4 {
		return fmt.Errorf("a picture has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	if err := c.appended(p, []byte{byte(paletteType), byte(colors), byte(colors >> 8), h[0]}, int(c.limit(size))); err != nil {
		return err
	}
	p.PTS = c.frame
	c.frame++
	c.audio = int(audio)
	return nil
}

// hnm reads the files of Cryo. A large chunk contains the chunks of one frame.
type hnm struct {
	*file
	left  uint32 // The number of frames that the file still has.
	chunk uint32 // The number of bytes that the large chunk still has.
}

func openHNM(f *file) error {
	const wide = 640
	h := &hnm{file: f}
	f.read = h.readPacket
	f.Skip(8)
	width, height := f.half(), f.half()
	f.Skip(4)
	h.left = f.Uint32(little)
	f.Skip(44)
	if width < 256 || width > wide || height < 150 || height > 480 {
		return fmt.Errorf("the dimensions %dx%d are not correct: %w", width, height, avutil.ErrInvalidData)
	}
	s := f.addVideo("hnm4video", width, height, 1, 24)
	s.WrapBits, s.Start, s.Extradata = 33, 0, []byte{0x40}
	if width == wide {
		s.Extradata[0] = 0x4A // The decoder must use the version HNM4A.
	}
	return nil
}

// size reads the size of a chunk.
func (h *hnm) size() uint32 { return h.Uint32(little) & 0xFFFFFF }

func (h *hnm) readPacket(p *avcodec.Packet) error {
	const header = 8
	if h.left == 0 || h.EOF() {
		return io.EOF
	}
	if h.chunk == 0 {
		size := h.size()
		if size < 4 {
			return fmt.Errorf("a chunk has only %d bytes: %w", size, avutil.ErrInvalidData)
		}
		h.chunk = size - 4
	}
	size, mark := h.size(), h.Tag()[:2]
	if size > h.chunk || size < header {
		h.in.Warn(fmt.Sprintf("the size %d of a chunk is not correct", size))
		h.Skip(int64(h.chunk - header))
		h.chunk = 0
	}
	h.chunk -= size
	switch mark {
	case "PL", "IZ", "IU":
		if mark != "PL" {
			h.left--
		}
		h.Skip(-header)
		return h.ReadPacket(p, int(size))
	case "SD": // The audio is not supported.
	default:
		h.in.Warn(fmt.Sprintf("the chunk %q is not known", mark))
	}
	h.Skip(int64(size - header))
	return nil
}

// gdvSizes contains the dimensions for each type of video.
var gdvSizes = map[int][2]int{
	0: {320, 200}, 1: {640, 200}, 2: {320, 167}, 3: {320, 180}, 4: {320, 400}, 5: {320, 170}, 6: {160, 85}, 7: {160, 83}, 8: {160, 90},
	9: {280, 128}, 10: {320, 240}, 11: {320, 201}, 16: {640, 400}, 17: {640, 200}, 18: {640, 180}, 19: {640, 167}, 20: {640, 170},
}

// gdv reads the files of Gremlin. Each frame has audio and then a picture.
type gdv struct {
	*file
	audio        int  // The size of an audio packet, or zero if there is no audio.
	audioIsNext  bool // The next packet contains audio.
	notFirst     bool // The program read the first picture.
	firstPalette [256]uint32
}

func openGDV(f *file) error {
	const hasAudio, stereo, has16Bits, compressed = 1, 2, 4, 8
	g := &gdv{file: f}
	f.read = g.readPacket
	f.Skip(4)
	kind, frames, rate, flags, samples := f.half(), f.half(), f.half(), f.half(), f.half()
	if rate == 0 {
		return fmt.Errorf("the frame rate is zero: %w", avutil.ErrInvalidData)
	}
	hasPalette := f.half()&1 != 0
	f.Skip(4)
	width, height := f.half(), f.half()
	if width == 0 || height == 0 {
		dimensions, known := gdvSizes[kind]
		if !known {
			dimensions = gdvSizes[10]
		}
		width, height = dimensions[0], dimensions[1]
	}
	s := f.addVideo("gdv", width, height, 1, int64(rate))
	s.Start, s.Duration, s.Frames = 0, int64(frames), int64(frames)
	if flags&hasAudio != 0 {
		id, channels, bytes := pcm8, 1, 1
		if flags&stereo != 0 {
			channels = 2
		}
		if flags&has16Bits != 0 {
			id, bytes = pcm16, 2
		}
		g.audio, g.audioIsNext = samples/rate*channels*bytes, true
		if flags&compressed != 0 {
			id = "gremlin_dpcm"
			g.audio /= 2
		}
		audio := f.addAudio(id, samples, 1, 0)
		audio.Layout, audio.Start = avutil.ChannelLayout{Channels: channels}, 0
	}
	if hasPalette {
		for i := range g.firstPalette { // The values have 6 bits.
			g.firstPalette[i] = 0xFF000000 | uint32(f.Byte())<<18 | uint32(f.Byte())<<10 | uint32(f.Byte())<<2
		}
	}
	return nil
}

func (g *gdv) readPacket(p *avcodec.Packet) error {
	const mark, header = 0x1305, 4
	if g.EOF() {
		return io.EOF
	}
	if g.audio > 0 && g.audioIsNext {
		if err := g.ReadPacket(p, g.audio); err != nil {
			return err
		}
		p.Stream, g.audioIsNext = 1, false
		return nil
	}
	if g.half() != mark {
		return fmt.Errorf("a picture does not have its mark: %w", avutil.ErrInvalidData)
	}
	if err := g.ReadPacket(p, header+g.half()); err != nil {
		return err
	}
	if g.audioIsNext = true; !g.notFirst {
		setPalette(p, &g.firstPalette)
		p.Key, g.notFirst = true, true
	}
	return nil
}
