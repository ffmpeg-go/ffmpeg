// The videos of id Software: RoQ and Cinematic
// Copyright (c) 2003 The FFmpeg project
// Copyright (c) 2007 Vitor Sessak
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

// Ported to Go from libavformat/idroqdec.c, idroqenc.c and idcin.c in FFmpeg 9.1.

package oldvideo

import (
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

const (
	roqMark             = "\x84\x10\xFF\xFF\xFF\xFF"
	roqDPCM  avcodec.ID = "roq_dpcm"
	roqVideo avcodec.ID = "roq"
)

func init() {
	roq := avformat.Descriptor{Name: "roq", LongName: "id RoQ"}
	register(avformat.DemuxerDescriptor{Descriptor: roq}, isMark(roqMark), openRoQ)
	roq.LongName, roq.Extensions = "raw id RoQ", []string{"roq"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: roq, AudioCodec: roqDPCM, VideoCodec: roqVideo, OneStreamPerType: true, OnlyUsualCodecs: true,
		New: func(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
			return &roqMuxer{avformat.RawMuxer{Out: out}}, nil
		},
	})
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "idcin", LongName: "id Cinematic"}, NoByteSeek: true,
	}, probeCinematic, openCinematic)
}

const roqHeader = 8 // The size of the header of a chunk.

// roq reads RoQ files. A file has no list of streams, thus the first chunk of a type adds the stream.
type roq struct {
	*file
	rate         int64
	video, audio *avformat.Stream
	frame        int64
	samples      uint32 // The time of the next audio packet.
}

func openRoQ(f *file) error {
	header, err := f.exact(roqHeader)
	if err != nil {
		return err
	}
	q := &roq{file: f, rate: int64(little.Uint16(header[6:]))}
	f.read = q.readPacket
	f.in.NoHeader = true
	return nil
}

func (q *roq) readPacket(p *avcodec.Packet) error {
	const (
		information         = 0x1001
		codebook, picture   = 0x1002, 0x1011
		soundMono, soundTwo = 0x1020, 0x1021
	)
	for {
		if q.EOF() {
			return io.EOF
		}
		header, err := q.exact(roqHeader)
		if err != nil {
			return err
		}
		kind, size := little.Uint16(header), int64(little.Uint32(header[2:]))
		if size > math.MaxInt32 {
			return fmt.Errorf("a chunk has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		size = q.limit(size)
		switch {
		case kind == information:
			if q.video == nil {
				if header, err = q.exact(roqHeader); err != nil {
					return err
				}
				q.video = q.addVideo(roqVideo, int(little.Uint16(header)), int(little.Uint16(header[2:])), 1, q.rate)
				q.video.WrapBits = 63
				size -= roqHeader
			}
			q.Skip(size)
		case (kind == codebook || kind == picture) && q.video == nil:
			return fmt.Errorf("a picture comes before the dimensions: %w", avutil.ErrInvalidData)
		case kind == codebook:
			return q.readCodebook(p, size)
		case kind == picture:
			position := q.Tell()
			err := q.prefixed(p, header, size)
			p.Stream, p.PTS, p.Position = q.video.Index, q.frame, position
			q.frame++
			return err
		case kind == soundMono || kind == soundTwo:
			q.addSound(int(kind-soundMono) + 1)
			position := q.Tell()
			err := q.prefixed(p, header, size)
			p.Stream, p.PTS, p.Position = q.audio.Index, int64(q.samples), position
			q.samples += uint32(size / int64(q.audio.Layout.Channels))
			return err
		default:
			return fmt.Errorf("the type %#x of a chunk is not known: %w", kind, avutil.ErrInvalidData)
		}
	}
}

// readCodebook reads a codebook and the picture after it. They are one packet.
//
// Parameters:
//   - p: receives the packet.
//   - size: the size of the codebook. The program read its header before.
func (q *roq) readCodebook(p *avcodec.Packet, size int64) error {
	start := q.Tell() - roqHeader
	q.Skip(size)
	header, err := q.exact(roqHeader)
	if err != nil {
		return err
	}
	size += int64(little.Uint32(header[2:])) + 2*roqHeader
	if size > math.MaxInt32 {
		return fmt.Errorf("a picture has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	q.SeekTo(start)
	if err := q.ReadPacket(p, int(size)); err != nil || int64(len(p.Data)) != size {
		p.Release()
		return fmt.Errorf("a picture is not complete: %w", avutil.ErrInvalidData)
	}
	p.Stream, p.PTS = q.video.Index, q.frame
	q.frame++
	return nil
}

// addSound adds the audio stream if it does not exist.
//
// Parameters:
//   - channels: the number of channels.
func (q *roq) addSound(channels int) {
	const rate, bits = 22050, 16
	if q.audio != nil {
		return
	}
	q.audio = q.addAudio(roqDPCM, rate, channels, bits)
	q.audio.WrapBits, q.audio.BitRate, q.audio.BlockAlign = 32, int64(channels*rate*bits), channels*bits
}

// roqMuxer writes the chunks that the packets contain, after a header with the frame rate.
type roqMuxer struct{ avformat.RawMuxer }

// WriteHeader implements [avformat.Muxer].
func (m *roqMuxer) WriteHeader() error {
	const usual, most = 30, 255
	rate := usual
	for _, s := range m.Out.Streams {
		if s.Type != avcodec.Video {
			continue
		}
		if s.AverageRate.Den != 1 {
			return fmt.Errorf("the frame rate %v is not an integer", s.AverageRate)
		}
		if rate = s.AverageRate.Num; rate > most || rate < 0 {
			return fmt.Errorf("the frame rate %d is larger than %d", rate, most)
		}
		if rate != usual {
			m.Out.Warn("For vintage compatibility fps must be 30")
		}
	}
	m.Out.Writer.WriteString(roqMark)
	m.Out.Writer.Uint16(uint16(rate))
	return nil
}

const (
	cinHeader = 20
	cinTables = 64 * 1024 // The size of the Huffman tables.
	cinRate   = 14        // The number of frames in one second.
)

// probeCinematic examines the values in the header, because the format has no mark.
//
// Parameters:
//   - start: the start of the file.
func probeCinematic(start audiofile.Head) int {
	const end = cinHeader + cinTables
	if len(start) < end+12 {
		return 0
	}
	width, height, rate := start.Number(little, 0), start.Number(little, 4), start.Number(little, 8)
	bytes, channels := start.Number(little, 12), start.Number(little, 16)
	if width == 0 || width > 1024 || height == 0 || height > 1024 || rate != 0 && (rate < 8000 || rate > 48000) ||
		bytes > 2 || channels > 2 || rate != 0 && (bytes == 0 || channels == 0) {
		return 0
	}
	first := end
	if start.Number(little, end) == 1 {
		first += 768 // There is a palette before the picture.
	}
	if first+12 > len(start) || start.Number(little, first+8) != width*height {
		return 1
	}
	return avformat.ProbeScoreExtension
}

// cinematic reads id Cinematic files. A picture and an audio packet follow each other.
type cinematic struct {
	*file
	start        int64 // The position of the first packet.
	video, audio *avformat.Stream
	sizes        [2]int // The sizes of the audio packets. The program uses them in turn.
	second       bool   // The next audio packet has the second size.
	sound        bool   // The next packet is audio.
}

func openCinematic(f *file) error {
	width, height, rate, bytes, channels := f.int32(), f.int32(), f.int32(), f.int32(), f.int32()
	if f.EOF() {
		return io.EOF
	}
	if avutil.CheckImageSize(width, height) != nil {
		return fmt.Errorf("the dimensions %dx%d are not correct: %w", width, height, avutil.ErrInvalidData)
	}
	if rate != 0 && (rate < cinRate || bytes < 1 || bytes > 2 || channels < 1 || channels > 2) {
		return fmt.Errorf("the audio has %d Hz, %d channels and %d bytes: %w", rate, channels, bytes, avutil.ErrInvalidData)
	}
	c := &cinematic{file: f, video: f.addVideo("idcin", width, height, 1, cinRate)}
	f.read, f.seek = c.readPacket, c.rewind
	c.video.WrapBits, c.video.Start = 33, 0
	var err error
	if c.video.Extradata, err = f.Bytes(cinTables); err != nil {
		return err
	}
	if rate > 0 {
		id := pcm8
		if bytes == 2 {
			id = pcm16
		}
		c.audio = f.addAudio(id, rate, channels, 8*bytes)
		c.audio.Tag, c.audio.WrapBits, c.audio.Start = 1, 63, 0
		setBitRate(c.audio)
		first := rate / cinRate
		c.sizes = [2]int{first * bytes * channels, first * bytes * channels}
		if rate%cinRate != 0 {
			c.sizes[1] += bytes * channels
		}
	}
	c.start = f.Tell()
	return nil
}

func (c *cinematic) readPacket(p *avcodec.Packet) error {
	if c.EOF() {
		return io.EOF
	}
	if !c.sound {
		c.sound = c.audio != nil
		return c.readPicture(p)
	}
	size := c.sizes[0]
	if c.second {
		size = c.sizes[1]
	}
	if err := c.ReadPacket(p, size); err != nil {
		return err
	}
	p.Stream, p.Duration = c.audio.Index, int64(size/c.audio.BlockAlign)
	c.second, c.sound = !c.second, false
	return nil
}

// readPicture reads a video packet. It can start with a palette.
//
// Parameters:
//   - p: receives the packet.
func (c *cinematic) readPicture(p *avcodec.Packet) error {
	const newPalette, end = 1, 2
	command := c.Uint32(little)
	var palette [256]uint32
	switch command {
	case newPalette:
		data, err := c.exact(int64(3 * len(palette)))
		if err != nil {
			return err
		}
		palette = cinematicPalette(data)
	case end:
		return fmt.Errorf("the end of the video: %w", avutil.ErrInvalidData)
	}
	if c.EOF() {
		return io.EOF
	}
	size := int64(c.Uint32(little))
	if size < 4 || size > math.MaxInt32-4 {
		return fmt.Errorf("a picture has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	size -= 4
	c.Skip(4) // The number of decoded bytes.
	if err := c.ReadPacket(p, int(size)); err != nil {
		return err
	}
	if int64(len(p.Data)) != size {
		p.Release()
		return fmt.Errorf("a picture is not complete: %w", avutil.ErrInvalidData)
	}
	if command == newPalette {
		setPalette(p, &palette)
		p.Key = true
	}
	p.Stream, p.Duration = c.video.Index, 1
	return nil
}

// cinematicPalette returns the colors of a palette. The values have 6 bits or 8 bits.
//
// Parameters:
//   - data: the values of red, green and blue.
func cinematicPalette(data []byte) (palette [256]uint32) {
	shift := 2
	for _, value := range data {
		if value > 63 {
			shift = 0
		}
	}
	for i := range palette {
		rgb := data[3*i:]
		color := uint32(rgb[0])<<16 | uint32(rgb[1])<<8 | uint32(rgb[2])
		color = 0xFF000000 | color<<shift
		if shift == 2 {
			color |= color >> 6 & 0x30303 // The lowest bits are a copy of the highest bits.
		}
		palette[i] = color
	}
	return palette
}

// rewind goes to the first frame, because the file has no index.
func (c *cinematic) rewind(*avformat.Stream, int64, avformat.SeekFlags) error {
	if err := c.SeekTo(c.start); err != nil {
		return errors.Join(avutil.ErrUnsupported, err)
	}
	c.in.SetNextTimes(c.video, 0)
	c.sound, c.second = false, false
	return nil
}
