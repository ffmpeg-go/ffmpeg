// The videos of the games Wing Commander III and of Sierra
// Copyright (c) 2003-2004 The FFmpeg project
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

// Ported to Go from libavformat/wc3movie.c and sierravmd.c in FFmpeg 9.1.

package oldvideo

import (
	"bytes"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "wc3movie", LongName: "Wing Commander III movie"},
	}, func(start audiofile.Head) int {
		if start.Has(0, "FORM") && start.Has(8, "MOVE") {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openCommander)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "vmd", LongName: "Sierra VMD"},
	}, probeVMD, openVMD)
}

// cString returns the text before the first zero.
//
// Parameters:
//   - data: the bytes.
func cString(data []byte) string {
	text, _, _ := bytes.Cut(data, []byte{0})
	return string(text)
}

// commander reads the files of Wing Commander III.
type commander struct {
	*file
	frame   int64
	pending avcodec.Packet // The palettes for the next picture.
}

const commanderHeader = 8 // The size of the header of a chunk.

// chunk reads the header of a chunk.
func (c *commander) chunk() (mark string, size uint32) {
	mark = c.Tag()
	return mark, (c.Big32() + 1) &^ 1
}

// keep adds a chunk to the next video packet. The program read the header of the chunk before.
//
// Parameters:
//   - size: the size of the chunk with its header.
func (c *commander) keep(size int) {
	c.Skip(-commanderHeader)
	if len(c.pending.Data) == 0 {
		c.pending.Position = c.Tell()
	}
	c.AppendPacket(&c.pending, size)
}

func openCommander(f *file) error {
	const formSize, palette = 12, 768
	c := &commander{file: f}
	f.read = c.readPacket
	width, height := 320, 165
	f.Skip(formSize)
	for mark, size := c.chunk(); ; {
		switch mark {
		case "SOND", "INDX":
			f.Skip(int64(size))
		case "_PC_":
			f.Skip(12)
		case "BNAM":
			name, err := f.exact(int64(size))
			if err != nil {
				return err
			}
			f.in.Metadata.Set("title", cString(name))
		case "SIZE":
			width, height = f.int32(), f.int32()
		case "PALT":
			c.keep(commanderHeader + palette)
		default:
			return fmt.Errorf("the chunk %q is not known: %w", mark, avutil.ErrInvalidData)
		}
		mark, size = c.chunk()
		if f.EOF() {
			return fmt.Errorf("the header is not complete: %w", avutil.ErrInvalidData)
		}
		if mark == "BRCH" {
			break
		}
	}
	const rate = 15
	f.addVideo("xan_wc3", width, height, 1, rate).WrapBits = 33
	s := f.addAudio(pcm16, 22050, 1, 16)
	setBitRate(s)
	s.Tag, s.BlockAlign = 1, 16
	s.SetTimeBase(33, 1, rate)
	return nil
}

func (c *commander) readPacket(p *avcodec.Packet) error {
	for {
		mark, size := c.chunk()
		if c.EOF() {
			return fmt.Errorf("the file has no more chunks: %w", avutil.ErrInvalidData)
		}
		switch mark {
		case "BRCH":
		case "SHOT": // The number of the new palette.
			c.keep(commanderHeader + 4)
		case "VGA ":
			c.keep(int(int32(commanderHeader + size)))
			data, position, corrupt := c.pending.Data, c.pending.Position, c.pending.Corrupt
			c.pending = avcodec.Packet{}
			p.SetBuffer(nil, data)
			p.Stream, p.PTS, p.Position, p.Corrupt = 0, c.frame, position, corrupt
			return nil
		case "TEXT":
			if err := c.checkText(size); err != nil {
				return err
			}
		case "AUDI":
			err := c.ReadPacket(p, int(int32(size)))
			p.Stream, p.PTS = 1, c.frame
			c.frame++
			return err
		default:
			return fmt.Errorf("the chunk %q is not known: %w", mark, avutil.ErrInvalidData)
		}
	}
}

// checkText reads the subtitles in three languages. The program does not use them, but an incorrect text stops the video.
//
// Parameters:
//   - size: the size of the chunk.
func (c *commander) checkText(size uint32) error {
	const most, languages = 1024, 3
	if size > most {
		return nil // As in FFmpeg, the next chunk starts here.
	}
	text, err := c.exact(int64(size))
	if err != nil {
		return nil
	}
	for i, rest := 0, text; i < languages; i++ {
		if len(rest) == 0 || bytes.IndexByte(rest[1:], 0) < 0 {
			return fmt.Errorf("the subtitles are not correct: %w", avutil.ErrInvalidData)
		}
		rest = rest[min(int(rest[0])+1, len(rest)):]
	}
	return nil
}

const (
	vmdHeader = 0x330
	vmdRecord = 16 // The size of the description of a chunk.
)

func probeVMD(start audiofile.Head) int {
	const mostSize, colorStart, colors = 2048, 28, 3 * 256
	if len(start) < 806 || start.Half(little, 0) != vmdHeader-2 {
		return 0
	}
	width, height := start.Half(little, 12), start.Half(little, 14)
	if (width == 0 || width > mostSize || height == 0 || height > mostSize) && start.Half(little, 804) != 22050 {
		return 0
	}
	if width != 0 && height != 0 {
		for _, value := range start[colorStart:][:colors] {
			if value > 0x3F { // A color has 6 bits.
				return 0
			}
		}
	}
	return avformat.ProbeScoreExtension
}

// vmd reads the files of Sierra.
type vmd struct {
	*file
	video, audio *avformat.Stream // They are nil if the file does not have them.
	chunks       []vmdChunk
	next         int
}

// vmdChunk is a chunk of the index.
type vmdChunk struct {
	stream   *avformat.Stream
	position int64
	size     int64
	time     int64
	record   []byte // The bytes before the data. The decoder needs them.
}

func openVMD(f *file) error {
	v := &vmd{file: f}
	f.read = v.readPacket
	f.SeekTo(0)
	header, err := f.exact(vmdHeader)
	if err != nil {
		return err
	}
	field := func(position int) int { return int(little.Uint16(header[position:])) }
	if width, height := field(12), field(14); width != 0 && height != 0 {
		id := avcodec.ID("vmdvideo")
		if string(header[24:27]) == "iv3" {
			if id = "indeo3"; width > 320 {
				width, height = width/2, height/2
			}
		}
		v.video = f.addVideo(id, width, height, 1, 10)
		v.video.WrapBits, v.video.Extradata = 33, header
	}
	if rate := field(804); rate != 0 {
		v.addAudio(rate, field(806), header[811])
	}
	if len(f.in.Streams) == 0 {
		return fmt.Errorf("the file has no streams: %w", avutil.ErrInvalidData)
	}
	f.SeekTo(int64(little.Uint32(header[812:])))
	return v.readIndex(field(6), field(18), field(808))
}

// addAudio adds the audio stream. Its time base is one block, and the video has the same time base.
//
// Parameters:
//   - rate: the sample rate.
//   - block: the size of a block. A negative number with 16 bits tells that the samples have 16 bits.
//   - flags: they tell if there are two channels.
func (v *vmd) addAudio(rate, block int, flags byte) {
	const stereo, stereoOfShivers = 0x80, 0x02
	bits, channels := 8, 1
	if block&0x8000 != 0 {
		bits, block = 16, 0x10000-block
	}
	if flags&stereo != 0 {
		channels = 2
	} else if flags&stereoOfShivers != 0 { // The game Shivers 2 gives the size for one channel.
		channels, block = 2, 2*block
	}
	v.audio = v.file.addAudio("vmdaudio", rate, channels, bits)
	setBitRate(v.audio)
	v.audio.BlockAlign, v.audio.WrapBits = block, 33
	v.audio.TimeBase = avutil.Rational{Num: 1, Den: 90000}
	for _, s := range v.in.Streams {
		s.SetTimeBase(33, int64(block), int64(rate*channels))
	}
}

// readIndex reads the positions of all chunks.
//
// Parameters:
//   - frames: the number of frames.
//   - chunks: the number of chunks of a frame.
//   - buffers: the number of blocks in the first audio chunk.
func (v *vmd) readIndex(frames, chunks, buffers int) error {
	const audio, video, entry = 1, 2, 6
	positions, err := v.exact(int64(frames * entry))
	if err != nil {
		return err
	}
	time := int64(0) // The time of the next audio chunk.
	for i := range frames {
		position := int64(little.Uint32(positions[entry*i+2:]))
		for range chunks {
			record, err := v.exact(vmdRecord)
			if err != nil {
				return err
			}
			size := int64(little.Uint32(record[2:]))
			if size > 1<<30-1 {
				return fmt.Errorf("a chunk has %d bytes: %w", size, avutil.ErrInvalidData)
			}
			switch {
			case record[0] == audio && v.audio != nil:
				v.chunks = append(v.chunks, vmdChunk{v.audio, position, size, time, record})
				if time == 0 {
					time = int64(buffers - 1)
				} else {
					time++
				}
			case record[0] == video && v.video != nil && size > 0:
				v.chunks = append(v.chunks, vmdChunk{v.video, position, size, int64(i), record})
			}
			position += size
		}
	}
	return nil
}

func (v *vmd) readPacket(p *avcodec.Packet) error {
	if v.next >= len(v.chunks) {
		return io.EOF
	}
	c := &v.chunks[v.next]
	v.SeekTo(c.position)
	if v.limit(c.size) != c.size {
		return fmt.Errorf("a chunk is not complete: %w", avutil.ErrInvalidData)
	}
	record := c.record
	if c.stream.ID == "indeo3" {
		record = nil
	}
	position := v.Tell()
	err := v.prefixed(p, record, c.size)
	p.Stream, p.PTS, p.Position = c.stream.Index, c.time, position
	v.next++
	return err
}
