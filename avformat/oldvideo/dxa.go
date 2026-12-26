// The videos of the DXA, BFI and Bethesda Softworks formats
// Copyright (c) 2007 Benjamin Larsson
// Copyright (c) 2007 Konstantin Shishkov
// Copyright (c) 2007 Nicholas Tung
// Copyright (c) 2008 Sisir Koppaka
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

// Ported to Go from libavformat/dxa.c, bfi.c and bethsoftvid.c in FFmpeg 9.1.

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
		Descriptor: avformat.Descriptor{Name: "dxa", LongName: "DXA"},
	}, func(start audiofile.Head) int {
		const most = 2048
		width, height := start.Half(big, 11), start.Half(big, 13)
		if start.Has(0, "DEXA") && width > 0 && width <= most && height > 0 && height <= most {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openDXA)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "bfi", LongName: "Brute Force & Ignorance"},
	}, isMark("BF&I"), openBFI)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "bethsoftvid", LongName: "Bethesda Softworks VID"},
	}, func(start audiofile.Head) int {
		switch {
		case !start.Has(0, "VID\x00"):
			return 0
		case !start.Has(4, "\x02"):
			return avformat.ProbeScoreMax / 4
		}
		return avformat.ProbeScoreMax
	}, openBethesda)
}

// dxa reads DXA files. The file contains a complete WAVE file before the pictures.
type dxa struct {
	*file
	frames         int   // The number of frames that the file still has.
	video, audio   int64 // The positions of the next frame and of the next audio packet.
	audioLeft      int64 // The number of audio bytes that the file still has.
	block          int64 // The size of an audio packet.
	audioWasBefore bool  // The last packet contained audio.
}

func openDXA(f *file) error {
	const interlaced, doubleHeight = 0x80, 0x40
	d := &dxa{file: f}
	f.read = d.readPacket
	if f.Tag() != "DEXA" {
		return fmt.Errorf("the file does not have the DXA mark: %w", avutil.ErrInvalidData)
	}
	flags := f.Byte()
	if d.frames = int(f.Big16()); d.frames == 0 {
		return fmt.Errorf("the file contains no frames: %w", avutil.ErrInvalidData)
	}
	num, den := int64(1), int64(10)
	switch delay := int32(f.Big32()); {
	case delay > 0:
		num, den = int64(delay), 1000
	case delay < 0 && delay > math.MinInt32:
		num, den = -int64(delay), 100_000
	}
	width, height := int(f.Big16()), int(f.Big16())
	if flags&(interlaced|doubleHeight) != 0 {
		height /= 2
	}
	s := f.addVideo("dxa", width, height, num, den)
	s.WrapBits = 33
	if f.Tag() == "WAVE" {
		if err := d.readWave(); err != nil {
			return err
		}
	}
	d.video = f.Tell()
	f.in.Start = 0
	f.in.SetDuration(avutil.Rescale(int64(d.frames), 1_000_000*num, den, avutil.RoundNearest))
	return nil
}

// readWave reads the header of the audio.
func (d *dxa) readWave() error {
	size := d.Big32()
	d.video = d.Tell() + int64(size)
	d.Skip(16)
	parameters, err := riff.ReadWaveHeader(d.Reader, int64(d.Uint32(little)), little, d.in.Warn)
	if err != nil {
		return err
	}
	s := d.in.AddStream(parameters, avutil.Rational{Num: 1, Den: 90000})
	s.SetTimeBase(64, 1, int64(parameters.SampleRate))
	for d.Tell() < d.video && !d.EOF() {
		mark := d.Tag()
		if d.audioLeft = int64(d.Uint32(little)); mark == "data" {
			break
		}
		d.Skip(d.audioLeft)
	}
	d.block = int64(int32((d.audioLeft + int64(d.frames) - 1) / int64(d.frames)))
	if align := int64(parameters.BlockAlign); align != 0 && d.block >= 0 {
		d.block = (d.block - 1 + align) / align * align
	}
	if d.block < 0 || d.block > math.MaxInt32 {
		return fmt.Errorf("the audio has %d bytes: %w", d.audioLeft, avutil.ErrInvalidData)
	}
	d.audio = d.Tell()
	d.SeekTo(d.video)
	return nil
}

func (d *dxa) readPacket(p *avcodec.Packet) error {
	if !d.audioWasBefore && d.audioLeft > 0 {
		d.audioWasBefore = true
		d.SeekTo(d.audio)
		size := min(d.audioLeft, d.block)
		if err := d.ReadPacket(p, int(size)); err != nil || int64(len(p.Data)) != size {
			return fmt.Errorf("an audio packet is not complete: %w", avutil.ErrInvalidData)
		}
		p.Stream = 1
		d.audioLeft -= size
		d.audio = d.Tell()
		return nil
	}
	const palette, frameHeader, mostSize = 768, 5, 0xFFFFFF
	d.SeekTo(d.video)
	var before []byte // The palette for the frame.
	for !d.EOF() && d.frames > 0 {
		mark := make([]byte, 4)
		switch d.Read(mark) {
		case 0:
			return io.EOF
		case len(mark):
		default:
			return fmt.Errorf("the type of a chunk is not complete: %w", avutil.ErrInvalidData)
		}
		size := uint32(0)
		switch string(mark) {
		case "CMAP":
			colors, err := d.exact(palette)
			if err != nil {
				return err
			}
			before = append(mark, colors...)
			continue
		case "NULL":
		case "FRAM":
			header, err := d.exact(frameHeader)
			if err != nil {
				return err
			}
			if size = big.Uint32(header[1:]); size > mostSize {
				return fmt.Errorf("a frame has %d bytes: %w", size, avutil.ErrInvalidData)
			}
			mark = append(mark, header...)
		default:
			return fmt.Errorf("the chunk %q is not known: %w", mark, avutil.ErrInvalidData)
		}
		if err := d.prefixed(p, append(before, mark...), int64(size)); err != nil {
			return err
		}
		d.frames--
		d.video, d.audioWasBefore = d.Tell(), false
		return nil
	}
	return io.EOF
}

// bfi reads BFI files. Each chunk has audio and then a picture.
type bfi struct {
	*file
	left             int   // The number of frames that the file still has.
	samples, frame   int64 // The times of the next packets.
	picture          int   // The size of the next picture.
	pictureIsWaiting bool  // The next packet is a picture.
}

func openBFI(f *file) error {
	const colors = 768
	b := &bfi{file: f}
	f.read = b.readPacket
	f.Skip(8)
	start := f.int32()
	if b.left = f.int32(); start < 3 || b.left < 0 {
		return fmt.Errorf("the header with the start %d and %d frames is not correct: %w", start, b.left, avutil.ErrInvalidData)
	}
	f.Skip(12)
	rate := f.int32()
	f.Skip(12)
	s := f.addVideo("bfi", f.int32(), f.int32(), 1, int64(rate))
	s.WrapBits, s.PixelFormat = 32, avutil.PixelFormatPAL8
	s.Frames, s.Duration = int64(b.left), int64(b.left)
	f.Skip(8)
	var err error
	if s.Extradata, err = f.exact(colors); err != nil {
		return err
	}
	samples := f.int32()
	if samples <= 0 {
		return fmt.Errorf("the sample rate %d is not correct: %w", samples, avutil.ErrInvalidData)
	}
	audio := f.addAudio(pcm8, samples, 1, 8)
	audio.BitRate = 8 * int64(samples)
	return f.SeekTo(int64(start - 3))
}

func (b *bfi) readPacket(p *avcodec.Packet) error {
	if b.left == 0 || b.EOF() {
		return io.EOF
	}
	if b.pictureIsWaiting {
		if b.picture <= 0 {
			b.pictureIsWaiting = false
			return avformat.ErrAgain
		}
		if err := b.ReadPacket(p, b.picture); err != nil {
			return err
		}
		p.PTS = b.frame
		b.frame += int64(len(p.Data) / b.picture) // An incomplete picture has no duration.
		b.left--
		b.pictureIsWaiting = false
		return nil
	}
	const mark = "IVAS"
	for found := b.Tag(); found != mark; found = found[1:] + string([]byte{b.Byte()}) {
		if b.EOF() {
			return fmt.Errorf("the next chunk is not in the file: %w", avutil.ErrInvalidData)
		}
	}
	size := b.int32()
	b.int32()
	audio := b.int32()
	b.int32()
	picture := b.int32()
	if audio < 0 || picture < audio || size < picture {
		return fmt.Errorf("the parts of a chunk are not in order: %w", avutil.ErrInvalidData)
	}
	b.picture = size - picture
	if err := b.ReadPacket(p, picture-audio); err != nil {
		return err
	}
	p.PTS, p.Stream = b.samples, 1
	b.samples += int64(len(p.Data))
	b.pictureIsWaiting = true
	return nil
}

// bethesda reads the VID files of Bethesda Softworks. The file does not give the sizes of the pictures.
type bethesda struct {
	*file
	width, height int
	delay         int // The usual duration of a frame.
	rate          int // The sample rate of the audio.
	video, audio  *avformat.Stream
	palette       []byte // The palette for the next picture, or nil.
	atEnd         bool
}

// These are the types of the blocks.
const (
	bethesdaInter       = 0x01
	bethesdaPalette     = 0x02
	bethesdaIntra       = 0x03
	bethesdaInterOffset = 0x04
	bethesdaEnd         = 0x14
	bethesdaFirstAudio  = 0x7C
	bethesdaAudio       = 0x7D
)

func openBethesda(f *file) error {
	const usualRate = 11111
	b := &bethesda{file: f, rate: usualRate}
	f.read = b.readPacket
	f.Skip(7)
	b.width, b.height, b.delay = f.half(), f.half(), f.half()
	f.half()
	if err := avutil.CheckImageSize(b.width, b.height); err != nil {
		return err
	}
	f.in.NoHeader = true // The first packets add the streams.
	return nil
}

func (b *bethesda) readPacket(p *avcodec.Packet) (err error) {
	const paletteSize = 768
	for {
		if b.atEnd || b.EOF() {
			return io.EOF
		}
		switch kind := b.Byte(); kind {
		case bethesdaPalette:
			if b.palette, err = b.exact(paletteSize); err != nil {
				return err
			}
		case bethesdaFirstAudio:
			b.half()
			b.rate = 1_000_000 / (256 - int(b.Byte()))
			return b.readAudio(p)
		case bethesdaAudio:
			return b.readAudio(p)
		case bethesdaInter, bethesdaInterOffset, bethesdaIntra:
			return b.readPicture(p, kind)
		default:
			b.atEnd = kind == bethesdaEnd
			return fmt.Errorf("the block %#02x is not a packet: %w", kind, avutil.ErrInvalidData)
		}
	}
}

// readAudio reads an audio packet.
//
// Parameters:
//   - p: receives the packet.
func (b *bethesda) readAudio(p *avcodec.Packet) error {
	if b.audio == nil {
		b.audio = b.addAudio(pcm8, b.rate, 1, 8)
		b.audio.BitRate, b.audio.Start = 8*int64(b.rate), 0
	}
	size := b.half()
	if err := b.ReadPacket(p, size); err != nil {
		return err
	}
	if len(p.Data) != size {
		return fmt.Errorf("an audio packet is not complete: %w", avutil.ErrInvalidData)
	}
	p.Stream, p.Duration, p.Key = b.audio.Index, int64(size), true
	return nil
}

// readPicture reads a video packet. The function must count the pixels to find the end of the packet.
//
// Parameters:
//   - p: receives the packet.
//   - kind: the type of the block.
func (b *bethesda) readPicture(p *avcodec.Packet, kind byte) error {
	if b.video == nil {
		if b.audio == nil {
			b.in.Warn("the time base is not certain because there is no audio before the first picture")
		}
		b.video = b.addVideo("bethsoftvid", b.width, b.height, 185, int64(b.rate))
	}
	position, data := b.Tell()-1, []byte{kind}
	duration := b.delay + b.half()
	take := func(size int) error {
		part, err := b.exact(int64(size))
		data = append(data, part...)
		return err
	}
	if kind == bethesdaInterOffset {
		if err := take(2); err != nil {
			return err
		}
	}
	// A code gives the number of the next pixels. The high bit shows that the pixels have the same color or do not change.
	for left := b.width * b.height; ; {
		code := b.Byte()
		data = append(data, code)
		count := int(code & 0x7F)
		if code >= 0x80 {
			if kind == bethesdaIntra {
				data = append(data, b.Byte())
			}
		} else if count > 0 {
			if err := take(count); err != nil {
				return err
			}
		}
		if left -= count; left < 0 {
			return fmt.Errorf("a picture has too many pixels: %w", avutil.ErrInvalidData)
		}
		if left == 0 { // The code for the end is not always there.
			if b.Byte() != 0 {
				b.Skip(-1)
			}
			break
		}
		if code == 0 {
			break
		}
	}
	p.SetBuffer(nil, data)
	p.Position, p.Stream, p.Duration, p.Key = position, b.video.Index, int64(duration), kind == bethesdaIntra
	if b.palette != nil {
		p.SideData.Set(avcodec.SidePalette, b.palette)
		b.palette = nil
	}
	return nil
}
