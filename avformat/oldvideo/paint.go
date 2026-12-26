// The pictures of Microsoft Paint for Windows 1 and 2
// Copyright (c) 2020 Peter Ross (pross@xvid.org)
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

// Ported to Go from libavformat/mspdec.c in FFmpeg 9.1.

package oldvideo

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

const (
	paintRaw        = "DanM" // The mark of a file without compression.
	paintCompressed = "LinS"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "msp", LongName: "Microsoft Paint (MSP))"}, NoTimestamps: true,
	}, func(start audiofile.Head) int {
		if len(start) <= 32 || !start.Has(0, paintRaw) && !start.Has(0, paintCompressed) {
			return 0
		}
		sum := uint16(0)
		for i := 0; i <= 24; i += 2 {
			sum ^= start.Half(little, i)
		}
		if sum != 0 {
			return 0
		}
		return avformat.ProbeScoreMax
	}, openPaint)
}

func openPaint(f *file) error {
	id := avcodec.ID("msp2")
	if f.Tag() == paintRaw {
		id = avcodec.RawVideo
	}
	width, height := f.half(), f.half()
	s := f.addVideo(id, width, height, 1, 90000)
	s.PixelFormat = avutil.PixelFormatMONOBLACK
	s.Aspect.Num, s.Aspect.Den = f.half(), f.half()
	f.Skip(20)
	size, compressed := 2*height, id != avcodec.RawVideo
	if !compressed {
		var err error
		if size, err = avutil.ImageSize(s.PixelFormat, width, height); err != nil {
			return err
		}
	}
	if size <= 0 {
		return fmt.Errorf("the picture is empty: %w", avutil.ErrInvalidData)
	}
	f.read = func(p *avcodec.Packet) error {
		if err := f.ReadPacket(p, size); err != nil {
			return err
		}
		p.Key = true
		if !compressed {
			return nil
		}
		if len(p.Data) != size {
			return fmt.Errorf("the table with the sizes of the lines is not complete: %w", avutil.ErrInvalidData)
		}
		data := 0
		for i := 0; i < size; i += 2 {
			data += int(little.Uint16(p.Data[i:]))
		}
		return f.AppendPacket(p, data)
	}
	return nil
}
