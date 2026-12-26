// Autodesk FLIC animations
// Copyright (c) 2003 The FFmpeg project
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

// Ported to Go from libavformat/flic.c in FFmpeg 9.1.

package oldvideo

import (
	"errors"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

const (
	flicHeader   = 128
	flicPreamble = 6 // The size and the type of a chunk.
	flicFLI      = 0xAF11
	flicFLC      = 0xAF12
	flicFLX      = 0xAF44
	flicFrame    = 0xF1FA
	flicFrame2   = 0xF5FA
	flicAudio    = 0xAAAA // The game "Terror from the Deep" uses this chunk.
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "flic", LongName: "FLI/FLC/FLX animation"},
	}, probeFLIC, openFLIC)
}

func probeFLIC(start audiofile.Head) int {
	if len(start) < flicHeader {
		return 0
	}
	mark := start.Half(little, 4)
	if mark != flicFLI && mark != flicFLC && mark != flicFLX ||
		start.Half(little, 16) != flicFrame && start.Number(little, 16) > 2000 ||
		start.Half(little, 8) > 4096 || start.Half(little, 10) > 4096 {
		return 0
	}
	return avformat.ProbeScoreMax - 1
}

// flic reads FLIC files.
type flic struct {
	*file
	video *avformat.Stream
	audio int   // The number of the audio stream.
	frame int64 // The number of the next frame.
}

func openFLIC(f *file) error {
	const usualDuration, carpetHeader = 5, 12
	header, err := f.exact(flicHeader)
	if err != nil {
		return err
	}
	mark := little.Uint16(header[4:])
	duration := int64(little.Uint32(header[16:]))
	if duration == 0 {
		duration = usualDuration
	}
	width, height := int(little.Uint16(header[8:])), int(little.Uint16(header[10:]))
	if width == 0 || height == 0 {
		f.in.Warn("File with no specified width/height. Trying 640x480.")
		width, height = 640, 480
	}
	c := &flic{file: f, video: f.addVideo("flic", width, height, 0, 0)}
	f.read, f.seek = c.readPacket, c.seekFrame
	c.video.Extradata = header
	preamble, err := f.exact(flicPreamble)
	if err != nil {
		return err
	}
	f.Skip(-flicPreamble)
	switch {
	case little.Uint16(preamble[4:]) == flicAudio:
		const rate = 22050
		block := int(int32(little.Uint32(preamble)))
		s := f.addAudio(pcm8, rate, 1, 8)
		s.BlockAlign, c.audio = block, s.Index
		c.video.SetTimeBase(64, int64(block), rate) // The header has an incorrect value.
	case little.Uint16(header[16:]) == flicFrame: // The game "Magic Carpet" has files with a short header.
		c.video.SetTimeBase(64, usualDuration, 70)
		f.SeekTo(carpetHeader)
		c.video.Extradata = header[:carpetHeader:carpetHeader]
	case mark == flicFLI:
		c.video.SetTimeBase(64, duration, 70)
	case mark == flicFLC || mark == flicFLX:
		c.video.SetTimeBase(64, duration, 1000)
	default:
		return fmt.Errorf("the mark %#x is not correct: %w", mark, avutil.ErrInvalidData)
	}
	return nil
}

func (c *flic) readPacket(p *avcodec.Packet) error {
	position := c.Tell()
	for !c.EOF() {
		preamble, err := c.exact(flicPreamble)
		if err != nil {
			break
		}
		size, kind := little.Uint32(preamble), little.Uint16(preamble[4:])
		switch {
		case (kind == flicFrame || kind == flicFrame2) && size > flicPreamble:
			err = c.prefixed(p, preamble, int64(size)-flicPreamble)
			p.Stream, p.PTS, p.Key, p.Position = c.video.Index, c.frame, c.frame == 0, position
			if c.frame == 0 {
				c.video.AddEntry(avformat.IndexEntry{Position: position, Time: 0, Size: int(size), Key: true})
			}
			c.frame++
		case kind == flicAudio:
			c.Skip(10) // The size of the chunk does not contain these bytes.
			err = c.prefixed(p, nil, int64(size))
			p.Stream, p.Position, p.Key = c.audio, position, true
		default:
			c.Skip(int64(size - flicPreamble))
			continue
		}
		if c.EOF() {
			return io.EOF
		}
		return err
	}
	return io.EOF
}

func (c *flic) seekFrame(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	if s != c.video {
		return errors.New("the program can only find the time of a picture")
	}
	i := s.Entries.Search(time, flags)
	if i < 0 {
		i = s.Entries.Search(time, flags^avformat.SeekBackward)
	}
	if i < 0 {
		return errors.New("the index does not have the time")
	}
	c.frame = s.Entries[i].Time
	c.SeekTo(s.Entries[i].Position)
	return nil
}
