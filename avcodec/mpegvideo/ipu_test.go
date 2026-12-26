// Tests of the IPU video decoder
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

package mpegvideo

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

const ipuHeaderSize = 16 // The number of bytes before the first picture of a file.

// randomIPU makes a file with random macroblocks.
//
// Parameters:
//   - seed: selects the file.
//   - count: the number of pictures.
func randomIPU(seed uint64, count int) []byte {
	g := &generator{Rand: rand.New(rand.NewPCG(seed, 1)), chroma: 1}
	flip := func() bool { return g.IntN(2) == 0 }
	g.width, g.height = 17+g.IntN(80), 17+g.IntN(80)
	g.columns, g.rows = (g.width+15)/16, (g.height+15)/16
	for range count {
		g.isMPEG2, g.usesNonLinearScales, g.usesIntraBook, g.alternateOrder, g.frameOnly = flip(), flip(), flip(), flip(), flip()
		g.precision = 0
		if g.isMPEG2 {
			g.precision = g.IntN(4)
		} else {
			g.usesIntraBook = false // FFmpeg ignores the flag for these pictures.
		}
		for _, flag := range []bool{!g.isMPEG2, g.usesNonLinearScales, g.usesIntraBook, g.alternateOrder, false, !g.frameOnly} {
			g.Flag(flag)
		}
		g.Bits(2, uint32(g.precision))
		g.scale = 1
		g.resetMeans()
		for i := range g.columns * g.rows {
			if i > 0 {
				g.Bits(1, 1)
			}
			hasScale := flip()
			if g.Flag(!hasScale); hasScale {
				g.Bits(1, 1)
			}
			if !g.frameOnly {
				g.Flag(flip())
			}
			if hasScale {
				g.writeScale()
			}
			for block := range 6 {
				g.writeIntraBlock(block)
			}
		}
		g.writeCode(codeIPUEnd)
	}
	order := binary.LittleEndian
	file := order.AppendUint32([]byte("ipum"), uint32(len(g.Bytes())+ipuHeaderSize-8))
	file = order.AppendUint16(order.AppendUint16(file, uint16(g.width)), uint16(g.height))
	return append(order.AppendUint32(file, uint32(count)), g.Bytes()...)
}

// decodeIPU returns the samples of all pictures of a file, and the number of pictures.
//
// Parameters:
//   - tb: the test.
//   - file: the file. Its header must have a size that is not zero.
func decodeIPU(tb testing.TB, file []byte) (samples []byte, count int) {
	tb.Helper()
	order := binary.LittleEndian
	d, err := newIPUDecoder(&avcodec.Parameters{
		ID: avcodec.IPU, Width: int(order.Uint16(file[8:])), Height: int(order.Uint16(file[10:])),
	}, avutil.NewOptions(nil))
	if err != nil {
		tb.Fatal(err)
	}
	for _, p := range codectest.Parse(tb, avcodec.IPU, file[ipuHeaderSize:], 100) {
		// If a picture is damaged, the decoder does not show it. The caller examines the number of pictures.
		_ = d.Decode(&avcodec.Packet{Data: p}, func(f *avutil.Frame) error {
			samples = codectest.AppendImage(samples, f)
			count++
			return nil
		})
	}
	return samples, count
}

// TestIPU compares the pictures of random files with those of FFmpeg. Some files are damaged.
func TestIPU(t *testing.T) {
	if got, _ := decodeIPU(t, randomIPU(1, 5)); crc32.ChecksumIEEE(got) != 0x93faa2ad {
		t.Errorf("got the checksum %08x", crc32.ChecksumIEEE(got))
	}
	for seed := range 80 {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			file, damaged := randomIPU(uint64(seed), 5), seed%4 == 0
			if damaged {
				file[len(file)/2] ^= 0x10
			}
			got, count := decodeIPU(t, file)
			if !damaged && count != 5 {
				t.Errorf("got %d pictures", count)
			}
			name := filepath.Join(t.TempDir(), "input.ipu")
			if err := os.WriteFile(name, file, 0o600); err != nil {
				t.Fatal(err)
			}
			want := reftest.FFmpeg(t, "-cpuflags", "0", "-i", name, "-fps_mode", "passthrough", "-f", "rawvideo", "-")
			if !bytes.Equal(got, want) {
				t.Errorf("the pictures are different: got %d bytes, want %d", len(got), len(want))
			}
		})
	}
}

// FuzzIPU decodes damaged files. The decoder must not fail with a panic.
func FuzzIPU(f *testing.F) {
	for seed := range uint64(4) {
		f.Add(randomIPU(seed, 2))
	}
	f.Fuzz(func(t *testing.T, file []byte) {
		if len(file) < ipuHeaderSize || file[8] == 0 || file[10] == 0 || file[9] > 2 || file[11] > 2 {
			t.Skip()
		}
		decodeIPU(t, file)
	})
}
