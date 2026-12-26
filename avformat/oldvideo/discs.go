// Formats of game discs and of karaoke discs
// Copyright (c) 2015-2016 Florian Nouwt
// Copyright (c) 2017 Adib Surani
// Copyright (c) 2020 Paul B Mahol
// Copyright (c) 2026 Link Mauve
// Copyright (c) 2012 Paul B Mahol
// Copyright (C) 2021 Paul B Mahol
// Copyright (c) 2009 Michael Tison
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

// Ported to Go from libavformat/mods.c, libavformat/mgsts.c, libavformat/imx.c, and libavformat/cdg.c in FFmpeg 9.1.

package oldvideo

import (
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "mods", LongName: "MobiClip MODS", Extensions: []string{"mods"}},
		GenericIndex: true,
	}, func(start audiofile.Head) int {
		if start.Has(0, "MODSN3\x0a\x00") && start.Number(big, 8) != 0 && start.Number(big, 12) != 0 && start.Number(big, 16) != 0 {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openMODS)
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "mgsts", LongName: "Metal Gear Solid: The Twin Snakes"},
		GenericIndex: true,
	}, func(start audiofile.Head) int {
		if start.Number(big, 0) == 0x0E && start.Number(big, 4) == snakesHeader && start.Number(big, 12) == 0x34 {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openSnakes)
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "simbiosis_imx", LongName: "Simbiosis Interactive IMX", Extensions: []string{"imx"}},
		GenericIndex: true,
	}, func(start audiofile.Head) int {
		if start.Has(0, "IMAX") && start.Number(little, 4) != 0 && start.Half(little, 8) != 0 && start.Half(little, 10) == 0x102 {
			return avformat.ProbeScoreExtension + 10
		}
		return 0
	}, openSimbiosis)
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "cdg", LongName: "CD Graphics", Extensions: []string{"cdg"}},
		GenericIndex: true,
	}, probeCDG, openCDG)
}

// openMODS reads the header and the list of the key frames. The list follows the last packet.
//
// Parameters:
//   - f: the file.
func openMODS(f *file) error {
	const secondParts = 0x1000000 // The frame rate is the number of these parts.
	f.Skip(8)
	frames := int64(f.Uint32(little))
	width, height := f.int32(), f.int32()
	s := f.addVideo("mobiclip", width, height, secondParts, int64(f.int32()))
	s.Frames, s.Duration = frames, frames
	f.Skip(16)
	end, count := int64(f.Uint32(little)), f.int32()
	f.SeekTo(end)
	for range count {
		at, position := f.Uint32(little), f.Uint32(little)
		if f.EOF() {
			return fmt.Errorf("the list of the key frames is not complete: %w", avutil.ErrInvalidData)
		}
		s.AddEntry(avformat.IndexEntry{Position: int64(position), Time: int64(at), Key: true})
	}
	if len(s.Entries) == 0 {
		return fmt.Errorf("the file has no key frame: %w", avutil.ErrInvalidData)
	}
	f.in.SetNextTimes(s, s.Entries[0].Time)
	f.SeekTo(s.Entries[0].Position)
	f.read = func(p *avcodec.Packet) error {
		position := f.Tell()
		if f.EOF() || position == end {
			return io.EOF
		}
		if err := f.ReadPacket(p, int(f.Uint32(little)>>14)); err != nil {
			return err
		}
		p.Position = position
		if i := s.Entries.Search(s.NextTime(), 0); i >= 0 && s.Entries[i].Position == position {
			p.Key, p.PTS, p.DTS = true, s.Entries[i].Time, s.Entries[i].Time
		}
		return nil
	}
	return nil
}

const snakesHeader = 0x50 // The size of the header of a video in The Twin Snakes.

func openSnakes(f *file) error {
	const partHeader = 16
	f.Skip(4)
	if size := f.Big32(); size != snakesHeader {
		return fmt.Errorf("the header has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	f.Skip(20)
	frames := int64(f.Big32())
	rate := avutil.FromFloat(float64(math.Float32frombits(f.Big32())), math.MaxInt32)
	width, height := int(int32(f.Big32())), int(int32(f.Big32()))
	f.Skip(12)
	tag := f.Big32()
	s := f.addVideo(avformat.CodecFor(riff.VideoTags, tag), width, height, int64(rate.Den), int64(rate.Num))
	s.Tag, s.Parsing = tag, avformat.ParseHeaders
	s.Start, s.Frames, s.Duration = 0, frames, frames
	f.Skip(20)
	f.read = func(p *avcodec.Packet) error {
		if f.EOF() {
			return io.EOF
		}
		f.Skip(4)
		size := f.Big32()
		f.Skip(4)
		length := f.Big32()
		if size < length+partHeader {
			return fmt.Errorf("a part has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		if err := f.ReadPacket(p, int(int32(length))); err != nil {
			return err
		}
		p.Position -= partHeader
		p.Duration = 1
		f.Skip(int64(size - uint32(len(p.Data)+partHeader)))
		return nil
	}
	return nil
}

// openSimbiosis reads the header of a video from Simbiosis Interactive.
//
// Parameters:
//   - f: the file.
func openSimbiosis(f *file) error {
	const (
		end, palette, picture, sound = 0xAAFF, 0xAA98, 0xAA97, 0xAA99

		rate = 22050
	)
	f.Skip(4)
	frames := int64(f.Uint32(little))
	video := f.addVideo("simbiosis_imx", 0, 0, 1, int64(f.half()))
	video.PixelFormat, video.Start, video.Duration, video.Frames = avutil.PixelFormatPAL8, 0, frames, frames
	f.addAudio(pcm8, rate, 1, 0).Start = 0
	f.Skip(12)

	var colors [256]uint32
	isNew := false    // The palette is new, thus the next picture must have it.
	first := int64(0) // The position of the first picture.
	f.read = func(p *avcodec.Packet) error {
		position := f.Tell()
		for !f.EOF() {
			size, kind := f.Uint32(little), f.Uint32(little)
			switch kind {
			case end:
				return io.EOF
			case palette:
				if size > uint32(3*len(colors)) {
					return fmt.Errorf("the palette has %d bytes: %w", size, avutil.ErrInvalidData)
				}
				for i := range size / 3 {
					red, green, blue := uint32(f.Byte()), uint32(f.Byte()), uint32(f.Byte())
					colors[i] = 0xFF<<24 | red<<18 | green<<10 | blue<<2
				}
				isNew = true
				continue
			case picture, sound:
			default:
				return fmt.Errorf("the type %#x of a part is not known: %w", kind, avutil.ErrInvalidData)
			}
			if kind == picture && first == 0 {
				first = position
			}
			if err := f.ReadPacket(p, int(int32(size))); err != nil {
				return err
			}
			p.Position, p.Duration = position, 1
			if kind == sound {
				p.Stream, p.Duration, p.Key = 1, int64(int32(size)), true
			} else if isNew {
				setPalette(p, &colors)
				isNew = false
				p.Key = p.Key || position <= first
			}
			return nil
		}
		return io.EOF
	}
	return nil
}

// These are the values of the packets on a disc with CD+G graphics.
const (
	cdgSize    = 24
	cdgRate    = 300 // The number of packets in one second.
	cdgMask    = 0x3F
	cdgCommand = 9
)

func probeCDG(start audiofile.Head) int {
	score := 0
	for i := 0; i+cdgSize <= len(start); i += cdgSize {
		switch start[i] & cdgMask {
		case cdgCommand:
			score++
		case 0:
		default:
			return 0
		}
	}
	return min(score, avformat.ProbeScoreMax)
}

func openCDG(f *file) error {
	const clearScreen = 1
	s := f.addVideo("cdgraphics", 0, 0, 1, cdgRate)
	s.WrapBits = 32
	if size := f.Size(); size >= 0 {
		s.Duration = size / cdgSize
	}
	f.read = func(p *avcodec.Packet) error {
		if err := f.ReadPacket(p, cdgSize); err != nil {
			return err
		}
		p.PTS = p.Position / cdgSize
		p.DTS = p.PTS
		if d := p.Data; p.Position == 0 || len(d) > 5 && d[0]&cdgMask == cdgCommand && d[1]&cdgMask == clearScreen && d[5]&0x0F == 0 {
			p.Key, p.Corrupt = true, false
		}
		return nil
	}
	return nil
}
