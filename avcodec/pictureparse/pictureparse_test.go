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

package pictureparse_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avcodec/pictureparse"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// stream is a stream with some pictures in one format.
type stream struct {
	id            avcodec.ID
	file          string // The name of a file in the directory avformat, or empty.
	repeat        int    // The number of times that the stream contains the file.
	sizes         []int  // The sizes of the pictures that FFmpeg finds.
	width, height int    // The dimensions that the parser finds, or zero. The width -1 stops the comparison.
}

var streams = []stream{
	{id: "bmp", file: "image2/testdata/joined.bmp", sizes: []int{630, 630, 630}},
	{id: "dpx", file: "image2/testdata/joined.dpx", sizes: []int{2240, 2240, 2240}},
	{id: "hdr", file: "image2/testdata/joined.hdr", sizes: []int{673, 675, 677}},
	{id: "jpeg2000", file: "image2/testdata/joined.j2k", sizes: []int{998, 991, 1001}},
	{id: "pam", file: "image2/testdata/joined.pam", sizes: []int{637, 637, 637}, width: 16, height: 12},
	{id: "pbm", file: "image2/testdata/joined.pbm", sizes: []int{33, 33, 33}, width: 16, height: 12},
	{id: "pgm", file: "image2/testdata/joined.pgm", sizes: []int{205, 205, 205}, width: 16, height: 12},
	{id: "pgmyuv", file: "image2/testdata/joined.pgmyuv", sizes: []int{301, 301, 301}, width: 16, height: 12},
	{id: "phm", file: "image2/testdata/joined.phm", sizes: []int{1171, 1171, 1171}, width: 16, height: 12},
	{id: "ppm", file: "image2/testdata/joined.ppm", sizes: []int{589, 589, 589}, width: 16, height: 12},
	{id: "png", file: "image2/testdata/joined.png", sizes: []int{216, 225, 227}},
	{id: "qoi", file: "image2/testdata/joined.qoi", sizes: []int{279, 288, 285}},
	{id: "xbm", file: "image2/testdata/joined.xbm", sizes: []int{244, 244, 244}},
	{id: "xwd", file: "image2/testdata/joined.xwd", sizes: []int{687, 687, 687}},
	{id: "webp", file: "webp/testdata/3.webp", repeat: 3, sizes: []int{102, 102, 102}},
	{id: "jpegxl", file: "jpegxl/testdata/frames.jxl", repeat: 2, sizes: []int{256, 256}, width: 32, height: 32},
	{id: "jpegxl", file: "jpegxl/testdata/parts.jxl", repeat: 2, sizes: []int{688}, width: -1},
	{id: "cri", sizes: []int{40, 41, 40}},
	{id: "rw2", sizes: []int{44, 46, 44}},
}

// load returns the bytes of the stream.
//
// Parameters:
//   - tb: the test.
func (s *stream) load(tb testing.TB) []byte {
	tb.Helper()
	switch s.id {
	case "cri":
		picture := append([]byte{1, 0, 0, 0, 4, 0, 0, 0, 0xBA, 0xFE, 0x21, 0x43}, make([]byte, 28)...)
		return slices.Concat(picture, picture, []byte("z"), picture)
	case "rw2":
		picture := []byte("IIU\x00\x18\x00\x00\x00\x88\xe7\x74\xd8\xf8\x25\x1d\x4d\x94\x7a\x6e\x77\x82\x2b\x5d\x6a")
		picture = append(picture, make([]byte, 20)...)
		return slices.Concat(picture, picture, []byte("xy"), picture)
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "avformat", filepath.FromSlash(s.file)))
	if err != nil {
		tb.Fatal(err)
	}
	return bytes.Repeat(data, max(s.repeat, 1))
}

// parse gives a stream to a parser in blocks and returns the pictures.
//
// Parameters:
//   - id: the codec.
//   - data: the stream.
//   - block: the size of a block.
func parse(id avcodec.ID, data []byte, block int) (pictures [][]byte, format avcodec.Parameters) {
	p := avcodec.NewParser(id)
	format = avcodec.Parameters{Type: avcodec.Video, ID: id}
	for position, isEnd := 0, false; !isEnd; {
		part := data[position:min(position+block, len(data))]
		isEnd = len(part) == 0
		for {
			frame, used := p.Parse(&format, part, avutil.NoTimestamp, avutil.NoTimestamp, -1)
			if len(frame) > 0 {
				pictures = append(pictures, bytes.Clone(frame))
			}
			part = part[used:]
			position += used
			if len(part) == 0 && (!isEnd || len(frame) == 0) {
				break
			}
		}
	}
	return pictures, format
}

// TestParse finds the pictures. The size of the blocks has no effect.
func TestParse(t *testing.T) {
	for _, s := range streams {
		data := s.load(t)
		for _, block := range []int{1, 7, 64, 1024} {
			pictures, format := parse(s.id, data, block)
			var sizes []int
			for _, p := range pictures {
				sizes = append(sizes, len(p))
			}
			if !slices.Equal(sizes, s.sizes) || !bytes.Equal(bytes.Join(pictures, nil), data) {
				t.Errorf("%s, blocks of %d bytes: got the sizes %v, want %v", s.id, block, sizes, s.sizes)
			}
			if s.width >= 0 && (format.Width != s.width || format.Height != s.height) {
				t.Errorf("%s, blocks of %d bytes: got the dimensions %dx%d", s.id, block, format.Width, format.Height)
			}
		}
	}
}

// TestGIF finds the pictures of a GIF file. As in FFmpeg, very small blocks give fewer pictures.
func TestGIF(t *testing.T) {
	s := stream{id: "gif", file: "gif/testdata/loop.gif"}
	pictures, _ := parse(s.id, s.load(t), 64)
	var sizes []int
	for _, p := range pictures {
		sizes = append(sizes, len(p))
	}
	if want := []int{936, 54, 56, 55}; !slices.Equal(sizes, want) {
		t.Errorf("got the sizes %v, want %v", sizes, want)
	}
}

// FuzzParse gives damaged streams to the parsers. A parser must not fail, and it must not add bytes.
func FuzzParse(f *testing.F) {
	for i := range streams {
		f.Add(streams[i].load(f), uint8(i), uint16(64))
	}
	f.Fuzz(func(t *testing.T, data []byte, index uint8, block uint16) {
		pictures, _ := parse(streams[int(index)%len(streams)].id, data, int(block)+1)
		if n := len(bytes.Join(pictures, nil)); n > len(data) {
			t.Errorf("got %d bytes from %d bytes", n, len(data))
		}
	})
}

// BenchmarkParse measures the speed of the parsers with blocks of 4096 bytes, as the demuxers have.
func BenchmarkParse(b *testing.B) {
	for i := range streams {
		s := &streams[i]
		b.Run(string(s.id), func(b *testing.B) {
			data := bytes.Repeat(s.load(b), 20)
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				parse(s.id, data, 4096)
			}
		})
	}
}
