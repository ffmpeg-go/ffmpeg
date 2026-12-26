// Tests of the Lagarith decoder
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

package lagarith_test

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avcodec/lagarith"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// decoded has the name of each file in testdata, and the frames that FFmpeg 9.1 decodes from it. The original encoder,
// Lagarith 1.3.27, made the files. FFmpeg cannot decode some pictures of the file stored.ivf.
//
//go:embed testdata/decoded.txt
var decoded string

// TestDecode compares the pictures of small streams with those of FFmpeg.
func TestDecode(t *testing.T) { codectest.CheckVideoList(t, avcodec.Lagarith, "testdata", decoded) }

// TestDamaged compares the pictures of damaged streams with those of FFmpeg.
func TestDamaged(t *testing.T) {
	files, err := filepath.Glob("testdata/*.ivf")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for seed := range uint64(20) {
			t.Run(fmt.Sprint(filepath.Base(name), seed), func(t *testing.T) {
				codectest.CompareVideo(t, avcodec.Lagarith, damage(data, seed), "-max_error_rate", "1")
			})
		}
	}
}

// damage changes some bytes in each packet of an IVF file.
//
// Parameters:
//   - file: the file.
//   - seed: the start value of the random numbers.
func damage(file []byte, seed uint64) []byte {
	const header, packetHeader, planes = 32, 12, 9
	random := rand.New(rand.NewPCG(seed, 1))
	file = bytes.Clone(file)
	for rest := file[header:]; len(rest) > packetHeader; {
		size := int(binary.LittleEndian.Uint32(rest))
		packet := rest[packetHeader:][:size]
		rest = rest[packetHeader+size:]
		if size <= planes+1 {
			continue
		}
		for range 1 + random.IntN(3) {
			at := random.IntN(size)
			if random.IntN(2) == 0 { // The frequencies are at the start of a plane.
				at = planes + random.IntN(min(size-planes, 100))
			}
			packet[at] = byte(random.Uint32())
		}
		if random.IntN(3) == 0 {
			packet[planes] = byte(random.IntN(9)) // The type of the first plane.
		}
	}
	return file
}

// ignore gets a frame and does nothing.
func ignore(*avutil.Frame) error { return nil }

// FuzzDecode decodes damaged packets. The decoder must not fail with a panic.
func FuzzDecode(f *testing.F) {
	for _, name := range []string{"rgba.ivf", "stored.ivf", "unaligned.ivf", "yuy2.ivf", "yv12.ivf"} {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			f.Fatal(err)
		}
		const header, packetHeader = 32, 12
		f.Add(data[header+packetHeader:][:binary.LittleEndian.Uint32(data[header:])])
	}
	f.Fuzz(func(t *testing.T, packet []byte) {
		file := codectest.AppendIVF(nil, "LAGS", packet, packet)
		codectest.DecodeVideo(t, avcodec.Lagarith, file, ignore)
	})
}

// BenchmarkDecode measures the time for pictures with details.
func BenchmarkDecode(b *testing.B) {
	for _, name := range []string{"rgb.ivf", "yuy2.ivf", "yv12.ivf"} {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			b.Fatal(err)
		}
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				codectest.DecodeVideo(b, avcodec.Lagarith, data, ignore)
			}
		})
	}
}
