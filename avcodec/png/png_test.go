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

package png_test

import (
	"bytes"
	"compress/zlib"
	_ "embed"
	"encoding/binary"
	"hash/crc32"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avcodec/png"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/picturetest"
)

// archive has pictures from the encoders of FFmpeg, and pictures with properties that these encoders do not support.
const archive = "testdata/pictures.zip"

//go:embed testdata/pictures.txt
var list string

// TestPictures compares the decoders with the C version.
func TestPictures(t *testing.T) { picturetest.Check(t, archive, list) }

// FuzzPictures decodes damaged pictures.
func FuzzPictures(f *testing.F) { picturetest.Fuzz(f, archive) }

// BenchmarkPictures measures the speed of the decoders.
func BenchmarkPictures(b *testing.B) {
	picturetest.Benchmark(b, archive, "png/rgb24.png", "png/interlaced-rgb24.png", "apng/rgba.apng")
}

// chunk returns one part of a PNG file.
//
// Parameters:
//   - tag: the type.
//   - parts: the contents.
func chunk(tag string, parts ...[]byte) []byte {
	data := append([]byte(tag), slices.Concat(parts...)...)
	out := binary.BigEndian.AppendUint32(nil, uint32(len(data)-len(tag)))
	return binary.BigEndian.AppendUint32(append(out, data...), crc32.ChecksumIEEE(data))
}

// TestProperties adds text and the description of the colors to a picture, and examines the frame.
func TestProperties(t *testing.T) {
	var packed bytes.Buffer
	w := zlib.NewWriter(&packed)
	w.Write([]byte("contents"))
	w.Close()
	picture := picturetest.Load(t, archive)["png/rgb24.png"]
	// decode returns the frame of the picture with more chunks.
	decode := func(chunks ...[]byte) (out avutil.Frame) {
		const start = 8 + 25 // The signature and the chunk IHDR.
		file := slices.Insert(slices.Clone(picture), start, slices.Concat(chunks...)...)
		picturetest.NewStream(t, "png/new.png", file).Decode(t, func(f *avutil.Frame) error {
			out = avutil.Frame{Metadata: f.Metadata, SideData: f.SideData, Color: f.Color}
			return nil
		})
		return out
	}

	f := decode(
		chunk("tEXt", []byte("Title\x00caf\xE9")),
		chunk("zTXt", []byte("Comment\x00\x00"), packed.Bytes()),
		chunk("iCCP", []byte("name\x00\x00"), packed.Bytes()),
	)
	for key, want := range map[string]string{"Title": "café", "Comment": "contents"} {
		if got, _ := f.Metadata.Get(key); got != want {
			t.Errorf("%s is %q, want %q", key, got, want)
		}
	}
	want := avcodec.FrameICCProfile{Name: "name", Data: "contents"}
	if !slices.Contains(f.SideData, avutil.FrameData(want)) {
		t.Errorf("the frame has no color profile: %v", f.SideData)
	}

	f = decode(chunk("cICP", []byte{9, 16, 0, 1}))
	if f.Color.Primaries != avutil.PrimariesBT2020 || f.Color.Transfer != avutil.TransferSMPTE2084 {
		t.Errorf("the colors are %v and %v", f.Color.Primaries, f.Color.Transfer)
	}
}
