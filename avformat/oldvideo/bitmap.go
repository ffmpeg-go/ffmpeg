// The videos of the Bitmap Brothers and American Laser Games, and the videos of the Commodore CDTV
// Copyright (c) 2006, 2008 Peter Ross
// Copyright (c) 2011 Paul B Mahol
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

// Ported to Go from libavformat/jvdec.c, mm.c and cdxl.c in FFmpeg 9.1.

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
		Descriptor: avformat.Descriptor{Name: "jv", LongName: "Bitmap Brothers JV"},
	}, func(start audiofile.Head) int {
		if start.Has(0, "JV") && start.Has(4, " Compression by John M Phillips Copyright (C) 1995 The Bitmap Brothers Ltd.") {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openJV)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mm", LongName: "American Laser Games MM"}, GenericIndex: true,
	}, probeLaser, openLaser)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "cdxl", LongName: "Commodore CDXL video", Extensions: []string{"cdxl", "xl"}, Options: []string{"sample_rate", "frame_rate"},
		}, GenericIndex: true,
	}, probeCDXL, openCDXL)
}

// jv reads the files of the Bitmap Brothers. The entries of the audio stream are the index of the frames.
type jv struct {
	*file
	index  *avformat.Stream
	frames []jvFrame
	frame  int
	part   int // The next part of the frame: the audio, the picture, or the bytes that have no use.
}

// jvFrame has the sizes of the parts of a frame.
type jvFrame struct {
	audio, picture, palette int
	kind                    byte // The method of compression.
}

func openJV(f *file) error {
	const headerSize, entrySize, paletteSize, hasNoPicture = 0x68, 16, 768, 1
	j := &jv{file: f}
	f.read, f.seek = j.readPacket, j.seekFrame
	f.Skip(80)
	width, height, frames, delay := f.half(), f.half(), f.half(), f.half()
	f.Skip(4)
	j.index = f.addAudio(pcm8, f.half(), 1, 0)
	s := f.addVideo("jv", width, height, int64(delay), 1000)
	s.Duration, s.Frames = int64(frames), int64(frames)
	f.Skip(10)
	position, time := int64(headerSize+entrySize*frames), int64(0)
	for range frames {
		size := int(int32(f.Uint32(little)<<2) >> 2)
		frame := jvFrame{audio: f.int32(), picture: f.int32()}
		if f.Byte() != 0 {
			frame.palette = paletteSize
		}
		if (frame.picture|frame.audio)&^0xFFFFFF != 0 || size < frame.audio+frame.picture+frame.palette {
			frame = jvFrame{}
		}
		if f.Byte() != 0 {
			f.in.Warn("the audio codec is not supported")
		}
		frame.kind = f.Byte()
		f.Byte()
		entry := avformat.IndexEntry{Position: position, Size: size, Time: avutil.NoTimestamp, Key: frame.kind != hasNoPicture}
		if frame.audio > 0 {
			entry.Time = time
		}
		j.index.Entries = append(j.index.Entries, entry)
		j.frames = append(j.frames, frame)
		position += int64(size)
		time += int64(frame.audio)
	}
	return nil
}

func (j *jv) readPacket(p *avcodec.Packet) error {
	for !j.EOF() && j.frame < len(j.frames) {
		f, entry := &j.frames[j.frame], &j.index.Entries[j.frame]
		j.part++
		switch j.part {
		case 1:
			if f.audio == 0 {
				continue
			}
			if err := j.ReadPacket(p, f.audio); err != nil {
				return err
			}
			p.PTS, p.Key = entry.Time, true
			return nil
		case 2:
			size := f.picture + f.palette
			if size == 0 {
				continue
			}
			if err := j.appended(p, append(little.AppendUint32(nil, uint32(f.picture)), f.kind), size); err != nil {
				return err
			}
			p.Corrupt = len(p.Data) < size+5
			p.Stream, p.PTS, p.Key = 1, int64(j.frame), entry.Key
			return nil
		}
		j.Skip(int64(max(entry.Size-f.audio-f.picture-f.palette, 0)))
		j.frame++
		j.part = 0
	}
	if j.EOF() {
		return io.EOF
	}
	return fmt.Errorf("there are no more frames: %w", avutil.ErrInvalidData)
}

// seekFrame goes to the frame of a time.
//
// Parameters:
//   - s: the stream.
//   - time: the time.
//   - flags: the options.
func (j *jv) seekFrame(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	if flags&avformat.SeekByte != 0 {
		return avutil.ErrUnsupported
	}
	if s == j.index {
		time = int64(j.index.Entries.Search(time, flags))
	}
	frame := int(int32(time))
	if frame < 0 || frame >= len(j.frames) {
		return nil // The position does not change.
	}
	j.frame, j.part = frame, 0
	return j.SeekTo(j.index.Entries[frame].Position)
}

// These are the types of the chunks and the sizes of the headers in the files of American Laser Games.
const (
	laserRaw          = 0x02
	laserInter        = 0x05
	laserIntra        = 0x08
	laserIntraHalf    = 0x0C
	laserInterHalf    = 0x0D
	laserIntraQuarter = 0x0E
	laserInterQuarter = 0x0F
	laserAudio        = 0x15
	laserPalette      = 0x31

	laserVideoHeader  = 0x16
	laserAudioHeader  = 0x18
	laserAudioHeader2 = 0x1A
	laserChunkHeader  = 6
)

func probeLaser(start audiofile.Head) int {
	if len(start) < laserAudioHeader+laserChunkHeader || start.Half(little, 0) != 0 {
		return 0
	}
	header := start.Number(little, 2)
	if header != laserVideoHeader && header != laserAudioHeader && header != laserAudioHeader2 {
		return 0
	}
	within := func(position int, most uint16) bool {
		value := start.Half(little, position)
		return value > 0 && value <= most
	}
	if within(8, 60) && within(12, 2048) && within(14, 2048) && within(int(header), laserPalette) {
		return avformat.ProbeScoreExtension
	}
	return 0
}

func openLaser(f *file) error {
	const used = 10
	kind, size := f.half(), f.Uint32(little)
	if kind != 0 || size < used {
		return fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	}
	f.Skip(2)
	rate := f.half()
	f.Skip(2)
	f.addVideo("mmvideo", f.half(), f.half(), 1, int64(rate))
	if f.Skip(int64(size - used)); size >= laserAudioHeader {
		f.addAudio(pcm8, 8000, 1, 0)
	}
	f.read = f.readLaser
	return nil
}

// readLaser reads the next chunk with audio or a picture.
//
// Parameters:
//   - p: receives the packet.
func (f *file) readLaser(p *avcodec.Packet) error {
	for position := f.Tell(); ; {
		if f.EOF() {
			return io.EOF
		}
		header, err := f.exact(laserChunkHeader)
		if err != nil {
			return err
		}
		kind, size := little.Uint16(header), int(little.Uint16(header[2:]))
		switch kind {
		case laserRaw, laserPalette, laserInter, laserIntra, laserIntraHalf, laserInterHalf, laserIntraQuarter, laserInterQuarter:
			if err := f.prefixed(p, header, int64(size)); err != nil {
				return err
			}
			if kind != laserPalette {
				p.Duration = 1
			}
			p.Key = kind == laserRaw || kind == laserIntra
		case laserAudio:
			if len(f.in.Streams) < 2 {
				return fmt.Errorf("the header does not have the audio: %w", avutil.ErrInvalidData)
			}
			if err := f.ReadPacket(p, size); err != nil {
				return err
			}
			p.Stream, p.Duration = 1, int64(size)
		default:
			f.Skip(int64(size))
			continue
		}
		p.Position = position
		return nil
	}
}

// cdxl reads CDXL files. Each chunk has a header, a picture, and audio.
type cdxl struct {
	*file
	usualFrameRate  avutil.Rational // The rate for files that do not give it.
	usualSampleRate int
	header          []byte
	position        int64 // The position of the chunk.
	audioIsNext     bool
	video, audio    *avformat.Stream
}

const cdxlHeader = 32

// These are the bits of the second byte in the header of a chunk.
const (
	cdxlStereo = 0x10
	cdxlFormat = 0xE0
	cdxlChunky = 0x20 // The rows do not have padding.
)

func probeCDXL(start audiofile.Head) int {
	if len(start) < cdxlHeader {
		return 0
	}
	const special = 1
	kind, planes := start[0], start[19]
	palette, audio, rate := uint32(start.Half(big, 20)), uint32(start.Half(big, 22)), start.Half(big, 24)
	width, height := start.Half(big, 14), start.Half(big, 16)
	mostPalette := uint32(768)
	if kind == special {
		mostPalette = 512
	}
	switch {
	case kind > special, start[29]|start[30]|start[31] != 0, palette == 0, palette > mostPalette, audio == 0 && rate != 0,
		kind == 0 && (start[26] == 0 || rate == 0), planes != 6 && planes != 8 && planes != 24, start[18] != 0,
		width == 0, width > 640, height == 0, height > 480:
		return 0
	}
	if start[1]&cdxlStereo != 0 {
		audio *= 2
	}
	if start.Number(big, 2) <= palette+audio+cdxlHeader {
		return 0
	}
	score := avformat.ProbeScoreExtension + 10
	if start.Number(big, 6) != 0 { // The size of the chunk before.
		score /= 2
	}
	if start.Number(big, 10) != 1 { // The number of the frame.
		score /= 2
	}
	return score
}

func openCDXL(f *file) error {
	c := &cdxl{file: f, header: make([]byte, cdxlHeader)}
	c.usualSampleRate = f.options.Int("sample_rate", 11025, 8000, math.MaxInt32)
	c.usualFrameRate = avutil.Option(f.options, "frame_rate", avutil.Rational{Num: 15, Den: 1}, avutil.ParseFrameRate)
	f.read = c.readPacket
	f.seek = func(*avformat.Stream, int64, avformat.SeekFlags) error {
		c.audioIsNext = false
		return avutil.ErrUnsupported // The generic method finds the time.
	}
	f.in.NoHeader = true // The first packets add the streams.
	return nil
}

func (c *cdxl) readPacket(p *avcodec.Packet) error {
	if c.EOF() {
		return io.EOF
	}
	h := c.header
	if !c.audioIsNext {
		if c.position = c.Tell(); c.Read(h) != cdxlHeader {
			return io.EOF
		}
	}
	kind, planes := h[0], uint64(h[19])
	width, height := uint64(big.Uint16(h[14:])), uint64(big.Uint16(h[16:]))
	aligned := (width + 15) &^ 15
	if kind > 1 || planes == 0 || aligned*height*planes > math.MaxInt32 {
		return fmt.Errorf("the header of a chunk is not correct: %w", avutil.ErrInvalidData)
	}
	if h[1]&cdxlFormat == cdxlChunky {
		aligned = width
	}
	channels, mostPalette := 1, 768-256*int(kind)
	if h[1]&cdxlStereo != 0 {
		channels = 2
	}
	audio := int(big.Uint16(h[22:]) * uint16(channels))
	palette := int(big.Uint16(h[20:]))
	picture := palette + int(aligned*height*planes/8)
	size := int(big.Uint32(h[2:]))
	if palette > mostPalette || size < audio+picture+cdxlHeader {
		return fmt.Errorf("the size of a chunk is not correct: %w", avutil.ErrInvalidData)
	}
	samples := int(big.Uint16(h[24:]))
	if samples == 0 && audio > 0 {
		samples = c.usualSampleRate
	}
	total := c.Size()
	if c.audioIsNext {
		if c.audio == nil {
			c.audio = c.addAudio("pcm_s8_planar", samples, channels, 0)
			if c.audio.Start = 0; total > 0 {
				c.audio.Duration = total / int64(size) * int64(audio) / int64(channels)
			}
		}
		if err := c.ReadPacket(p, audio); err != nil {
			return err
		}
		p.Stream, p.Duration = c.audio.Index, int64(audio/channels)
		c.audioIsNext = false
	} else {
		if c.video == nil {
			rate := avutil.Rational{Num: int(h[26]), Den: 1}
			if rate.Num == 0 {
				if rate = c.usualFrameRate; audio > 0 && samples > 0 {
					rate = avutil.Rational{Num: samples, Den: audio}
				}
			}
			c.video = c.addVideo("cdxl", int(width), int(height), int64(rate.Den), int64(rate.Num))
			if c.video.Start = 0; total > 0 {
				c.video.Frames = total / int64(size)
			}
		}
		if err := c.appended(p, append([]byte(nil), h...), picture); err != nil {
			return err
		}
		p.Stream, p.Duration, p.Key = c.video.Index, 1, true
		c.audioIsNext = audio > 0
	}
	if p.Position = c.position; !c.audioIsNext {
		c.Skip(int64(size - audio - picture - cdxlHeader))
	}
	return nil
}
