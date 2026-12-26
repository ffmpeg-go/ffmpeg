// Configuration of AV1 in MP4 and Matroska files
// Copyright (c) 2018 James Almer <jamrial@gmail.com>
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

// Ported to Go from libavformat/av1.c in FFmpeg 9.1.

package isom

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec/av1"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// AppendAV1 writes the contents of an av1C box at the end of a buffer.
//
// Parameters:
//   - dst: the buffer.
//   - extradata: the units with the headers, or the contents of a box. The function copies such contents as they are.
//   - sequence: true to include the sequence header.
func AppendAV1(dst, extradata []byte, sequence bool) ([]byte, error) {
	incorrect := fmt.Errorf("the AV1 configuration is not correct: %w", avutil.ErrInvalidData)
	if len(extradata) == 0 {
		return dst, incorrect
	}
	if extradata[0]&0x80 != 0 { // A unit never starts with this bit.
		if extradata[0]&0x7F != 1 || len(extradata) < 4 {
			return dst, incorrect
		}
		return append(dst, extradata...), nil
	}
	var header, metadata []byte
	var s av1.Sequence
	for u, err := range av1.Units(extradata) {
		if err != nil {
			return dst, err
		}
		if u.Type != av1.SequenceHeader && u.Type != av1.Metadata {
			continue
		}
		if len(u.Payload) == 0 || u.Type == av1.SequenceHeader && header != nil {
			return dst, incorrect
		}
		if u.Type == av1.Metadata {
			metadata = append(metadata, u.Data...)
			continue
		}
		if s, err = av1.ParseSequence(u.Payload); err != nil {
			return dst, err
		}
		header = u.Data
	}
	if header == nil {
		return dst, incorrect
	}
	w := bitio.NewWriter(make([]byte, 0, 4))
	w.Bits(8, 1<<7|1) // The marker and the version.
	w.Bits(3, uint32(s.Profile))
	w.Bits(5, uint32(s.Level))
	w.Bits(1, uint32(s.Tier))
	for _, flag := range []bool{s.BitDepth > 8, s.BitDepth == 12, s.Monochrome, s.HalfWidth, s.HalfHeight} {
		w.Flag(flag)
	}
	w.Bits(2, uint32(s.SamplePosition))
	w.Bits(8, 0)
	if dst = append(dst, w.Bytes()...); sequence {
		dst = append(dst, header...)
	}
	return append(dst, metadata...), nil
}
