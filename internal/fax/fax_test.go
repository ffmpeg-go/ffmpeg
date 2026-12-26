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

package fax

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// formats gives the number of each format in a TIFF file, and the value of its options.
var formats = [...]struct{ compression, options int }{Modified: {2, 0}, Group3: {3, 0}, Group3Changes: {3, 1}, Group4: {4, 0}}

// newRandom returns a random picture. The seed selects the format and the size.
//
// Parameters:
//   - seed: the seed of the random numbers.
func newRandom(seed uint64) (data []byte, rows [][]byte, format Format) {
	random := rand.New(rand.NewPCG(seed, 1))
	format = Format(seed % 4)
	width := 5 + random.IntN(100) // FFmpeg cannot decode some rows that have fewer pixels.
	if random.IntN(3) == 0 {
		width *= 60
	}
	data, rows = encode(random, width, 1+random.IntN(40), format, random.IntN(2) == 0)
	return data, rows, format
}

// pack puts 8 pixels in a byte.
//
// Parameters:
//   - rows: the pixels.
func pack(rows [][]byte) (packed []byte) {
	for _, row := range rows {
		start := len(packed)
		packed = append(packed, make([]byte, (len(row)+7)/8)...)
		for x, v := range row {
			packed[start+x>>3] |= v << (7 - x&7)
		}
	}
	return packed
}

// TestDecode decodes random pictures.
func TestDecode(t *testing.T) {
	for seed := range uint64(400) {
		data, rows, format := newRandom(seed)
		width := len(rows[0])
		stride := (width + 7) / 8
		got := bytes.Repeat([]byte{0x55}, stride*len(rows))
		if err := Decode(got, stride, width, len(rows), data, format); err != nil {
			t.Errorf("seed %d, width %d: %v", seed, width, err)
		} else if want := pack(rows); !bytes.Equal(got, want) {
			t.Errorf("seed %d: the pixels are not correct", seed)
		}
	}
}

// TestReference decodes random pictures in TIFF files with the C version. Some of the pictures are damaged.
func TestReference(t *testing.T) {
	for seed := range uint64(48) {
		data, rows, format := newRandom(seed)
		random := rand.New(rand.NewPCG(seed, 2))
		if seed >= 8 {
			for range 1 + random.IntN(3) {
				data[random.IntN(len(data))] ^= 1 << random.IntN(8)
			}
		}
		width, height := len(rows[0]), len(rows)
		file := binary.LittleEndian.AppendUint32([]byte("II*\x00"), uint32(8+len(data)))
		file = append(file, data...)
		tags := [][2]int{
			{0x100, width}, {0x101, height}, {0x103, formats[format].compression}, {0x106, 1}, {0x111, 8}, {0x116, height},
			{0x117, len(data)}, {0x124, formats[format].options},
		}
		file = binary.LittleEndian.AppendUint16(file, uint16(len(tags)))
		for _, tag := range tags {
			const long = 4
			for _, v := range [2]int{tag[0], long} {
				file = binary.LittleEndian.AppendUint16(file, uint16(v))
			}
			file = binary.LittleEndian.AppendUint32(file, 1)
			file = binary.LittleEndian.AppendUint32(file, uint32(tag[1]))
		}
		file = append(file, 0, 0, 0, 0)
		name := filepath.Join(t.TempDir(), "input")
		if err := os.WriteFile(name, file, 0o600); err != nil {
			t.Fatal(err)
		}
		want := reftest.FFmpeg(t, "-f", "tiff_pipe", "-i", name, "-f", "rawvideo", "-")
		got := make([]byte, (width+7)/8*height)
		_ = Decode(got, (width+7)/8, width, height, data, format)
		if !bytes.Equal(got, want) {
			t.Errorf("seed %d: the pixels are different from those of the C version", seed)
		}
	}
}

// FuzzDecode decodes damaged pictures.
func FuzzDecode(f *testing.F) {
	for seed := range uint64(8) {
		data, rows, format := newRandom(seed)
		f.Add(data, uint8(format), uint16(len(rows[0])))
	}
	f.Fuzz(func(t *testing.T, data []byte, format uint8, width uint16) {
		const height = 20
		size := int(width%5000) + 1
		stride := (size + 7) / 8
		_ = Decode(make([]byte, stride*height), stride, size, height, data, Format(format%4))
	})
}

// BenchmarkDecode measures the speed for a page of text.
func BenchmarkDecode(b *testing.B) {
	const width, height = 1728, 1000
	for _, format := range []Format{Group3, Group4} {
		b.Run([]string{Group3: "Group3", Group4: "Group4"}[format], func(b *testing.B) {
			data, _ := encode(rand.New(rand.NewPCG(1, 1)), width, height, format, true)
			dst := make([]byte, width/8*height)
			b.SetBytes(width * height)
			for b.Loop() {
				if err := Decode(dst, width/8, width, height, data, format); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
