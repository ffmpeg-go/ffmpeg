// Tests for the headers of JPEG XL pictures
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

package jpegxl

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"
)

// extend adds bytes with the value 1 to the start of a picture. At each position, such bytes are a frame of 1091 bytes.
//
// Parameters:
//   - start: the start of the picture.
func extend(start []byte) []byte {
	const size = 8000
	return append(bytes.Clone(start), bytes.Repeat([]byte{1}, size-len(start))...)
}

// describe returns the size of the header with the ICC profile, the number of frames and the size of the picture.
//
// Parameters:
//   - start: the start of the picture. Refer to extend.
func describe(start []byte) (string, error) {
	data := extend(start)
	h, err := Parse(data, NoTests)
	if err != nil {
		return "", err
	}
	position := h.Bits
	if h.HasICC {
		if position, err = SkipICC(data, position); err != nil {
			return "", err
		}
	}
	headerSize, frames := position, 0
	for isLast := false; !isLast; frames++ {
		f, err := ParseFrame(data, position, h)
		if err != nil {
			return "", err
		}
		position += int(f.Bits)
		isLast = f.IsLast
	}
	return fmt.Sprintf("%d %d %d", headerSize, frames, position), nil
}

// load reads the file with random headers. Each line has the start of a picture and the result of describe. FFmpeg finds
// the same sizes for these pictures.
//
// Parameters:
//   - tb: the test.
func load(tb testing.TB) (starts [][]byte, results []string) {
	text, err := os.ReadFile("testdata/headers.txt")
	if err != nil {
		tb.Fatal(err)
	}
	for line := range strings.Lines(string(text)) {
		digits, result, _ := strings.Cut(strings.TrimSpace(line), " ")
		start, err := hex.DecodeString(digits)
		if err != nil {
			tb.Fatal(err)
		}
		starts, results = append(starts, start), append(results, result)
	}
	return starts, results
}

// TestHeaders finds the size of random pictures.
func TestHeaders(t *testing.T) {
	starts, results := load(t)
	for i, start := range starts {
		if got, err := describe(start); got != results[i] {
			t.Errorf("picture %d: got %s (%v), want %s", i, got, err, results[i])
		}
	}
}

// TestLevels examines the pictures that a level does not permit.
func TestLevels(t *testing.T) {
	starts, _ := load(t)
	refused := 0
	for _, start := range starts {
		_, err5 := Parse(extend(start), Level5)
		_, err10 := Parse(extend(start), Level10)
		if err5 == nil && err10 != nil {
			t.Error("level 10 refuses a picture that level 5 permits")
		}
		if err5 != nil {
			refused++
		}
	}
	if refused == 0 {
		t.Error("level 5 permits all pictures")
	}
}

// TestCollect reads a codestream from the boxes of a container.
func TestCollect(t *testing.T) {
	for _, c := range []struct {
		name, data, stream string
		size               int
		isShort            bool
	}{
		{"one", "\x00\x00\x00\x0cJXL abcd\x00\x00\x00\x0cjxlcwxyz\x00\x00\x00\x08free", "wxyz", 24, false},
		{"parts", "\x00\x00\x00\x0ejxlp\x00\x00\x00\x00wx\x00\x00\x00\x0ejxlp\x80\x00\x00\x01yz", "wxyz", 20, false},
		{"long size", "\x00\x00\x00\x01jxlc\x00\x00\x00\x00\x00\x00\x00\x14wxyz", "wxyz", 20, false},
		{"to the end", "\x00\x00\x00\x00jxlcwxyz", "wxyz", 0, false},
		{"short", "\x00\x00\x00\x0cJXL abcd\x00\x00\x00", "", 0, true},
	} {
		collector := Collector{Most: 100}
		size, err := collector.Collect([]byte(c.data))
		if string(collector.Stream) != c.stream || size != c.size || (err != nil) != c.isShort {
			t.Errorf("%s: got %q, %d and %v", c.name, collector.Stream, size, err)
		}
	}
}

// FuzzHeaders reads damaged headers.
func FuzzHeaders(f *testing.F) {
	starts, _ := load(f)
	for _, start := range starts {
		f.Add(start)
	}
	f.Fuzz(func(_ *testing.T, data []byte) {
		h, err := Parse(data, NoTests)
		if err != nil {
			return
		}
		position := h.Bits
		if h.HasICC {
			if position, err = SkipICC(data, position); err != nil {
				return
			}
		}
		ParseFrame(data, position, h)
	})
}

// BenchmarkHeaders measures the speed of the parser.
func BenchmarkHeaders(b *testing.B) {
	starts, _ := load(b)
	for b.Loop() {
		for _, start := range starts {
			if _, err := describe(start); err != nil {
				b.Fatal(err)
			}
		}
	}
}
