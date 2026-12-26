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

// Ported to Go from libavcodec/tests/mpegaudiodecheader.c in FFmpeg 9.1.

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"

	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
)

// dumpHeaders shows the headers in a file with MPEG audio. It shows one line for frames with the same properties.
//
// Parameters:
//   - args: the name of the file.
func dumpHeaders(args []string) error {
	if len(args) != 1 {
		return errors.New("give one file")
	}
	data, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}
	const padding = 1 << 9
	var first mpegaudio.Header
	var code uint32
	offset, frames, total := 0, 0, 0
	show := func() {
		if frames == 0 {
			return
		}
		number := func(v bool) int {
			if v {
				return 1
			}
			return 0
		}
		fmt.Printf("offset=%d frames=%d header=%08X layer=%d sample_rate=%d bit_rate=%d crc=%d mode=%d mode_ext=%d "+
			"copyright=%d original=%d emphasis=%d private_bit=%d\n", offset, frames, code, first.Layer, first.SampleRate,
			first.BitRate, number(first.Protected), first.Mode, first.ModeExtension, number(first.Copyright),
			number(first.Original), first.Emphasis, number(first.Private))
	}
	position := 0
	if id3.Match(data, "ID3") {
		position = id3.Size(data)
	}
	for position+mpegaudio.HeaderSize <= len(data) {
		next := binary.BigEndian.Uint32(data[position:])
		h, err := mpegaudio.ParseHeader(next)
		if err != nil {
			position++
			continue
		}
		if encoded := h.Encode(); encoded != next {
			return fmt.Errorf("offset=%d header=%08X encoded back as %08X", position, next, encoded)
		}
		if next&^padding != code&^padding {
			show()
			frames = 0
		}
		if frames == 0 {
			offset, code, first = position, next, h
		}
		frames++
		total++
		position += max(h.FrameSize, 1)
	}
	show()
	fmt.Printf("frames=%d\n", total)
	if total == 0 {
		return errors.New("the file has no frames")
	}
	return nil
}
