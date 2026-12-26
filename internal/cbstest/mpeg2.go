// Random headers of MPEG-2 video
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

package cbstest

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegvideo"
)

// MPEG2 makes pictures with random headers. Some pictures start a sequence.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - seed: a number that selects the stream.
//   - count: the number of pictures.
func MPEG2(tb testing.TB, seed uint64, count int) (packets [][]cbs.Unit) {
	const (
		sequenceExtension, displayExtension, matrixExtension, panExtension, pictureExtension = 1, 2, 3, 7, 8

		mostSequence = 5 // The number of pictures in a sequence.
		mostSlices   = 4
	)
	g := NewGenerator(tb, avcodec.MPEG2Video, seed)
	var units []cbs.Unit
	add := func(size int, start ...byte) {
		tb.Helper()
		units = append(units, g.Unit(tb, int(start[0]), start, size, func(u *cbs.Unit) bool {
			switch h := u.Content.(type) {
			case *mpegvideo.RawSequenceHeader:
				h.FrameRateCode = min(h.FrameRateCode, 8) // FFmpeg refuses other codes.
			case *mpegvideo.RawExtension:
				if m, ok := h.Content.(*mpegvideo.RawQuantMatrices); ok && m.Intra.Load {
					m.ChromaIntra.Load = false // FFmpeg has the same memory for the two matrices. Thus it loses the first one.
				}
			case *mpegvideo.RawSlice:
				h.Data = append(h.Data, 0xFF)
			}
			// The data must not contain a start code.
			return !bytes.Contains(u.Data, []byte{0, 0, 1})
		}))
	}
	maybe := func(size int, start ...byte) {
		tb.Helper()
		if g.Random.IntN(2) == 0 {
			add(size, start...)
		}
	}

	for i := range count {
		units = nil
		if i%mostSequence == 0 {
			if i > 0 {
				packets[i-1] = append(packets[i-1], g.Unit(tb, mpegvideo.UnitSequenceEnd, []byte{mpegvideo.UnitSequenceEnd}, 0, nil))
			}
			add(8+2*64, mpegvideo.UnitSequence)
			add(6, mpegvideo.UnitExtension, sequenceExtension<<4|4, byte(g.Random.IntN(2))<<3|2) // The size has no more bits.
			maybe(9, mpegvideo.UnitExtension, displayExtension<<4|byte(g.Random.IntN(16)))
			add(4, mpegvideo.UnitGroup)
		}
		maybe(g.Random.IntN(20), mpegvideo.UnitUserData)
		add(12, mpegvideo.UnitPicture)
		add(8, mpegvideo.UnitExtension, pictureExtension<<4|byte(1+g.Random.IntN(15)))
		maybe(4*64+1, mpegvideo.UnitExtension, matrixExtension<<4|byte(g.Random.IntN(16)))
		maybe(14, mpegvideo.UnitExtension, panExtension<<4|byte(g.Random.IntN(16)))
		for j := range 1 + g.Random.IntN(mostSlices) {
			add(20+g.Random.IntN(20), byte(mpegvideo.UnitFirstSlice+j))
		}
		packets = append(packets, units)
	}
	return packets
}
