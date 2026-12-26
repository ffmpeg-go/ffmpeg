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

package codectest

import (
	"bytes"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/reftest"
)

// AppendImage adds the visible rows of all planes to data. The raw video of FFmpeg has the same order.
//
// Parameters:
//   - data: the memory that the function extends.
//   - f: the image.
func AppendImage(data []byte, f *avutil.Frame) []byte {
	descriptor := f.PixelFormat.Descriptor()
	sizes, err := avutil.ImageLinesizes(f.PixelFormat, f.Width)
	if err != nil {
		panic(err) // A decoder gives only images with a correct size.
	}
	for plane := range descriptor.Planes() {
		for y := range descriptor.PlaneHeight(plane, f.Height) {
			data = append(data, f.Data[plane][y*f.Linesize[plane]:][:sizes[plane]]...)
		}
	}
	return data
}

// DecodeVideo decodes a stream without a container.
//
// Parameters:
//   - tb: the test.
//   - id: the codec.
//   - data: the stream.
//   - emit: the function that gets each frame.
//
// The result is the number of packets that the decoder could not decode.
func DecodeVideo(tb testing.TB, id avcodec.ID, data []byte, emit func(*avutil.Frame) error) (failed int) {
	tb.Helper()
	descriptor, err := avcodec.FindDecoder(id)
	if err != nil {
		tb.Fatal(err)
	}
	stream := avcodec.Parameters{Type: avcodec.Video, ID: id}
	decoder, err := avcodec.OpenDecoder(descriptor, &stream, avutil.Rational{Num: 1, Den: 25}, avutil.NewOptions(nil))
	if err != nil {
		tb.Fatal(err)
	}
	defer avcodec.Close(decoder)
	for _, p := range Parse(tb, id, data, 4096) {
		if decoder.Decode(&avcodec.Packet{Data: p}, emit) != nil {
			failed++
		}
	}
	if err := decoder.Decode(nil, emit); err != nil {
		tb.Fatal(err)
	}
	return failed
}

// VideoSummary decodes a stream and describes the result in one line: the pixel format and the size of the last frame, the
// number of frames, and the checksum of the samples.
//
// Parameters:
//   - tb: the test.
//   - id: the codec.
//   - data: the stream.
func VideoSummary(tb testing.TB, id avcodec.ID, data []byte) string {
	tb.Helper()
	var (
		format string
		image  []byte
		frames int
		sum    uint32
	)
	DecodeVideo(tb, id, data, func(f *avutil.Frame) error {
		format = fmt.Sprintf("%s %dx%d", f.PixelFormat, f.Width, f.Height)
		image = AppendImage(image[:0], f)
		sum = crc32.Update(sum, crc32.IEEETable, image)
		frames++
		return nil
	})
	return fmt.Sprintf("%s %d %08x", format, frames, sum)
}

// CompareVideo compares the samples of all frames with those of the C version. It skips the test if there is no C version.
//
// Parameters:
//   - t: the test.
//   - id: the codec. Its name is also the name of the format for the stream.
//   - data: the stream.
func CompareVideo(t *testing.T, id avcodec.ID, data []byte) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	want := reftest.FFmpeg(t, "-threads", "1", "-f", string(id), "-i", file, "-fps_mode", "passthrough", "-f", "rawvideo", "-")
	var got []byte
	DecodeVideo(t, id, data, func(f *avutil.Frame) error {
		got = AppendImage(got, f)
		return nil
	})
	if bytes.Equal(got, want) {
		return
	}
	at := 0
	for at < min(len(got), len(want)) && got[at] == want[at] {
		at++
	}
	t.Errorf("got %d bytes, want %d bytes; the first difference is at byte %d", len(got), len(want), at)
}

// CheckVideoList decodes the files of a directory and compares each result with a line of a list. A line has the name of the
// file and the result of [VideoSummary].
//
// Parameters:
//   - t: the test.
//   - id: the codec.
//   - directory: the directory with the files.
//   - list: the lines.
func CheckVideoList(t *testing.T, id avcodec.ID, directory, list string) {
	for line := range strings.Lines(list) {
		name, want, _ := strings.Cut(strings.TrimSpace(line), " ")
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(directory, name))
			if err != nil {
				t.Fatal(err)
			}
			if got := VideoSummary(t, id, data); got != want {
				t.Errorf("got  %s\nwant %s", got, want)
			}
			t.Run("reference", func(t *testing.T) { CompareVideo(t, id, data) })
		})
	}
}
