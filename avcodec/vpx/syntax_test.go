// Tests of the headers of VP8 and VP9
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

package vpx_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/internal/cbstest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// TestSyntax reads and writes random headers.
func TestSyntax(t *testing.T) {
	for seed := range uint64(20) {
		cbstest.CheckCopy(t, avcodec.VP9, slices.Concat(cbstest.VP9(t, seed, 20)...))
	}
}

// TestTrace compares the elements of random headers with those of FFmpeg.
func TestTrace(t *testing.T) {
	for seed := range uint64(20) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			cbstest.CompareTrace(t, "ivf", cbstest.VP9File(t, seed, 20))
		})
	}
}

// TestTraceVP8 compares the elements of frames that contain only random bits with those of FFmpeg.
func TestTraceVP8(t *testing.T) {
	const frames, size = 20, 2000
	random := cbstest.NewGenerator(t, avcodec.VP8, 1).Random
	packets := make([][]byte, frames)
	for i := range packets {
		data := make([]byte, size)
		for j := range data {
			data[j] = byte(random.Uint32())
		}
		if i%4 == 0 { // A key frame.
			data[0] &^= 1
			copy(data[3:], "\x9D\x01\x2A\x80\x02\xE0\x01")
		} else {
			data[0] |= 1
		}
		packets[i] = data
	}
	cbstest.CompareTrace(t, "ivf", cbstest.IVF("VP80", packets))
}

// TestFilters compares the packets of the filters with those of FFmpeg.
func TestFilters(t *testing.T) {
	for seed := range uint64(8) {
		file := cbstest.VP9File(t, seed, 20)
		for _, description := range []string{
			"vp9_metadata", "vp9_metadata=color_space=bt2020:color_range=pc", "vp9_metadata=color_space=rgb",
			"vp9_metadata=color_range=tv", "vp9_superframe_split,vp9_metadata",
			"vp9_superframe_split,setts=dts=3*N:pts=3*N+9*mod(N*7\\,5),vp9_raw_reorder",
			"vp9_superframe_split,setts=dts=3*N:pts=if(mod(N\\,3)\\,3*N+7*mod(N*7\\,5)\\,NOPTS),vp9_raw_reorder",
		} {
			t.Run(fmt.Sprint(description, seed), func(t *testing.T) { cbstest.CompareFilter(t, "ivf", file, description) })
		}
	}
}

// FuzzSyntax reads the packets that the fuzzer makes. If the program can read a packet, it can also write the packet again.
func FuzzSyntax(f *testing.F) {
	for seed := range uint64(4) {
		for _, units := range cbstest.VP9(f, seed, 4) {
			f.Add(cbstest.Join(f, avcodec.VP9, [][]cbs.Unit{units}))
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if size := len(data); size == 0 || data[size-1]&0xE7 <= 0xC0 || data[size-1]&0xE0 != 0xC0 {
			// This is not a superframe with two or more frames. The last byte of a frame must not look like an index. Thus add
			// more bytes than a header can have.
			data = append(slices.Clip(data), make([]byte, 200)...)
		}
		cbstest.CheckDamaged(t, avcodec.VP9, data)
		cbstest.CheckDamaged(t, avcodec.VP8, data)
	})
}

// BenchmarkRead reads the headers of a stream.
func BenchmarkRead(b *testing.B) {
	cbstest.BenchmarkRead(b, avcodec.VP9, cbstest.Join(b, avcodec.VP9, [][]cbs.Unit{slices.Concat(cbstest.VP9(b, 1, 8)...)[:8]}))
}

// BenchmarkWrite writes the headers of a stream.
func BenchmarkWrite(b *testing.B) {
	cbstest.BenchmarkWrite(b, avcodec.VP9, cbstest.Join(b, avcodec.VP9, [][]cbs.Unit{slices.Concat(cbstest.VP9(b, 1, 8)...)[:8]}))
}
