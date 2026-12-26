// The formats of digital cinema cameras, astronomical cameras and Megalux
// Copyright (c) 2008 Baptiste Coudurier <baptiste dot coudurier at gmail dot com>
// Copyright (c) 2018 Paul B Mahol
// Copyright (c) 2010 Peter Ross <pross@xvid.org>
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

// Ported to Go from libavformat/r3d.c, libavformat/serdec.c, and libavformat/frmdec.c in FFmpeg 9.1.

package oldvideo

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "r3d", LongName: "REDCODE R3D"},
	}, func(start audiofile.Head) int {
		if start.Has(4, "RED1") {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openRED)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "ser", LongName: "SER (Simple uncompressed video format for astronomical capturing)", Extensions: []string{"ser"},
			Options: []string{"framerate"},
		},
		GenericIndex: true,
	}, isMark(lucamMark), openLucam)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "frm", LongName: "Megalux Frame"},
	}, func(start audiofile.Head) int {
		if start.Has(0, "FRM") && start.Half(little, 4) != 0 && start.Half(little, 6) != 0 {
			return avformat.ProbeScoreMax / 4
		}
		return 0
	}, openMegalux)
}

// red reads the files of RED cameras.
type red struct {
	*file
	video, audio *avformat.Stream // The audio is nil until the program finds the first packet, because the header has no sample rate.
	channels     int
}

// errAtom is the error for an atom that is not correct.
var errAtom = errors.New("an atom is not correct")

// readAtom reads the header of an atom. The result is the number of bytes that follow. It is negative if the header is not correct.
func (r *red) readAtom() (tag string, size int64) {
	const header = 8
	length := int32(r.Big32())
	if length >= 0 && length < header {
		return "", -1
	}
	return r.Tag(), int64(length) - header
}

func openRED(f *file) error {
	const tail = 48 + 8 // The size of the last atom.
	r := &red{file: f}
	tag, size := r.readAtom()
	if size < 0 || tag != "RED1" {
		return errAtom
	}
	if err := r.readHeader(); err != nil {
		return err
	}
	f.in.NoHeader = r.channels != 0
	f.read = r.readPacket
	start := f.Tell()
	f.in.SetDataStart(start)
	if !f.Seekable() {
		return nil
	}
	f.SeekTo(f.Size() - tail)
	if tag, _ := r.readAtom(); tag == "REOB" || tag == "REOF" || tag == "REOS" {
		if position := int64(f.Big32()); position != 0 {
			f.SeekTo(position)
			if tag, size := r.readAtom(); tag == "RDVO" {
				if err := r.readIndex(size); err != nil {
					return err
				}
			}
		}
	}
	return f.SeekTo(start)
}

// readHeader reads the first atom and adds the video stream.
func (r *red) readHeader() error {
	const nameSize = 257
	r.Skip(4)
	scale := int64(int32(r.Big32()))
	r.Skip(36)
	width, height := int(int32(r.Big32())), int(int32(r.Big32()))
	r.video = r.addVideo("jpeg2000", width, height, 1, scale)
	r.video.WrapBits = 32
	r.Skip(2)
	if rate := (avutil.Rational{Num: int(r.Big16()), Den: int(r.Big16())}); rate.Num > 0 && rate.Den > 0 {
		r.video.BaseRate, r.video.AverageRate = rate, rate
	}
	r.channels = int(r.Byte())
	name, err := r.Bytes(nameSize)
	if err != nil {
		return io.EOF
	}
	name, _, _ = bytes.Cut(name[:nameSize-1], []byte{0})
	r.video.Metadata.Set("filename", string(name))
	return nil
}

// readIndex reads the positions of the video packets.
//
// Parameters:
//   - size: the size of the atom.
func (r *red) readIndex(size int64) error {
	s := r.video
	hasRate := s.AverageRate.Num != 0
	count := int64(0)
	for limit := int64(uint32(size)) / 4; count < limit; count++ {
		position := r.Big32()
		if position == 0 {
			break
		}
		if !hasRate {
			continue
		}
		at := avutil.RescaleTime(count, s.AverageRate.Inverse(), s.TimeBase)
		if s.Entries.Add(avformat.IndexEntry{Position: int64(position), Time: at, Key: true}) < 0 {
			return fmt.Errorf("an entry of the index is not correct: %w", avutil.ErrInvalidData)
		}
	}
	if hasRate {
		s.Duration = avutil.RescaleTime(count, s.AverageRate.Inverse(), s.TimeBase)
	}
	return nil
}

func (r *red) readPacket(p *avcodec.Packet) error {
	for {
		tag, size := r.readAtom()
		if size < 0 {
			return errAtom
		}
		switch end := r.Tell() + size; {
		case tag == "REDV" && r.video.Discard != avcodec.DiscardAll:
			return r.readVideo(p, end)
		case tag == "REDA" && r.channels == 0:
			return errAtom
		case tag == "REDA" && (r.audio == nil || r.audio.Discard != avcodec.DiscardAll):
			return r.readAudio(p, end)
		}
		r.Skip(size)
	}
}

// readRest reads the packet at the end of an atom.
//
// Parameters:
//   - p: receives the packet.
//   - end: the position of the end of the atom.
func (r *red) readRest(p *avcodec.Packet, end int64) error {
	size := end - r.Tell()
	if size < 0 {
		return errAtom
	}
	return r.ReadPacket(p, int(size))
}

// readVideo reads an atom with a picture.
//
// Parameters: refer to readRest.
func (r *red) readVideo(p *avcodec.Packet, end int64) error {
	const shortHeader = 4
	at := int64(r.Big32())
	r.Skip(6)
	if r.Big16() > shortHeader {
		r.Skip(16)
	}
	if err := r.readRest(p, end); err != nil {
		return err
	}
	p.DTS = at
	if rate := r.video.AverageRate; rate.Num != 0 {
		p.Duration = int64(r.video.TimeBase.Den) * int64(rate.Den) / int64(rate.Num)
	}
	return nil
}

// readAudio reads an atom with audio. The first one adds the stream.
//
// Parameters: refer to readRest.
func (r *red) readAudio(p *avcodec.Packet, end int64) error {
	if r.audio == nil {
		r.audio = r.addAudio("pcm_s32be", 0, 0, 0)
		r.audio.Layout = avutil.ChannelLayout{Channels: r.channels}
		r.audio.SetTimeBase(32, 1, int64(r.video.TimeBase.Den))
	}
	at := int64(r.Big32())
	if r.audio.SampleRate = int(int32(r.Big32())); r.audio.SampleRate <= 0 {
		return fmt.Errorf("the sample rate is %d: %w", r.audio.SampleRate, avutil.ErrInvalidData)
	}
	samples := int64(int32(r.Big32()))
	r.Skip(12)
	if err := r.readRest(p, end); err != nil {
		return err
	}
	p.Stream, p.DTS = 1, at
	if samples > 0 {
		p.Duration = avutil.Rescale(samples, int64(r.audio.TimeBase.Den), int64(r.audio.SampleRate), avutil.RoundNearest)
	}
	return nil
}

const lucamMark = "LUCAM-RECORDER"

// lucamFormats contains the pixel formats: with 8 bits, with 16 bits, and with 16 bits and the other byte order.
var lucamFormats = map[uint32][3]avutil.PixelFormat{
	0:   {avutil.PixelFormatGRAY8, avutil.PixelFormatGRAY16LE, avutil.PixelFormatGRAY16BE},
	8:   {avutil.PixelFormatBAYERRGGB8, avutil.PixelFormatBAYERRGGB16LE, avutil.PixelFormatBAYERRGGB16BE},
	9:   {avutil.PixelFormatBAYERGRBG8, avutil.PixelFormatBAYERGRBG16LE, avutil.PixelFormatBAYERGRBG16BE},
	10:  {avutil.PixelFormatBAYERGBRG8, avutil.PixelFormatBAYERGBRG16LE, avutil.PixelFormatBAYERGBRG16BE},
	11:  {avutil.PixelFormatBAYERBGGR8, avutil.PixelFormatBAYERBGGR16LE, avutil.PixelFormatBAYERBGGR16BE},
	100: {avutil.PixelFormatRGB24, avutil.PixelFormatRGB48LE, avutil.PixelFormatRGB48BE},
	101: {avutil.PixelFormatBGR24, avutil.PixelFormatBGR48LE, avutil.PixelFormatBGR48BE},
}

// openLucam reads the header of an astronomical video.
//
// Parameters:
//   - f: the file.
func openLucam(f *file) error {
	const header = 178
	rate := avutil.Option(f.options, "framerate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate)
	f.Skip(18)
	color, isBig := f.Uint32(little), f.Uint32(little) != 0
	width, height, depth := f.int32(), f.int32(), f.int32()
	frames := int64(f.Uint32(little))
	f.Skip(136)
	formats, known := lucamFormats[color]
	if !known {
		return fmt.Errorf("the color type %d: %w", color, avutil.ErrUnsupported)
	}
	variant := 0
	if depth > 8 {
		if variant = 1; isBig {
			variant = 2
		}
	}
	s := f.addVideo(avcodec.RawVideo, width, height, int64(rate.Den), int64(rate.Num))
	s.PixelFormat, s.Frames, s.Duration = formats[variant], frames, frames
	size, err := avutil.ImageSize(s.PixelFormat, width, height)
	if err != nil {
		return err
	}
	s.BitRate = avutil.RescaleTime(int64(size), avutil.Rational{Num: 8, Den: 1}, s.TimeBase)
	end := header + frames*int64(size)
	f.read = func(p *avcodec.Packet) error {
		if f.Tell() >= end {
			return io.EOF
		}
		if err := f.ReadPacket(p, size); err != nil {
			return err
		}
		p.PTS = (p.Position - f.in.DataStart()) / int64(size)
		p.DTS = p.PTS
		return nil
	}
	return nil
}

// megaluxFormats contains the pixel formats. The first one has the number 1.
var megaluxFormats = []avutil.PixelFormat{
	avutil.PixelFormatRGB555LE, avutil.PixelFormatRGB0, avutil.PixelFormatRGB24, avutil.PixelFormatBGR0, avutil.PixelFormatBGRA,
}

// openMegalux reads the header of a file with one picture.
//
// Parameters:
//   - f: the file.
func openMegalux(f *file) error {
	f.Skip(3)
	kind := int(f.Byte()) - 1
	if kind < 0 || kind >= len(megaluxFormats) {
		return fmt.Errorf("the pixel format is not known: %w", avutil.ErrInvalidData)
	}
	width, height := f.half(), f.half()
	s := f.in.AddStream(avcodec.Parameters{
		Type: avcodec.Video, ID: avcodec.RawVideo, PixelFormat: megaluxFormats[kind], Width: width, Height: height,
	}, avutil.Rational{Num: 1, Den: 90000})
	isRead := false
	f.read = func(p *avcodec.Packet) error {
		if isRead {
			return io.EOF
		}
		size, err := avutil.ImageSize(s.PixelFormat, width, height)
		if err != nil {
			return fmt.Errorf("the dimensions are %dx%d: %w", width, height, avutil.ErrInvalidData)
		}
		if err := f.ReadPacket(p, size); err != nil {
			return err
		}
		if s.PixelFormat == avutil.PixelFormatBGRA {
			// The file has the transparency, but the pixel format has the opacity.
			for i := 3; i < len(p.Data); i += 4 {
				p.Data[i] = ^p.Data[i]
			}
		}
		isRead = true
		return nil
	}
	return nil
}
