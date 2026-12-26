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
package mjpeg_test

import (
	_ "embed"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avcodec/mjpeg"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/picturetest"
)

// archive has pictures with all sizes of the components, numbers of bits, and types of compression, and streams for the
// formats that contain JPEG pictures. Most pictures have random coefficients.
const archive = "testdata/pictures.zip"

//go:embed testdata/pictures.txt
var list string

// TestPictures compares the decoders with the C version.
func TestPictures(t *testing.T) { picturetest.Check(t, archive, list) }

// FuzzPictures decodes damaged pictures.
func FuzzPictures(f *testing.F) { picturetest.Fuzz(f, archive) }

// BenchmarkPictures measures the speed of the decoders.
func BenchmarkPictures(b *testing.B) {
	picturetest.Benchmark(b, archive, "mjpeg/encoder-yuvj420p.jpg", "mjpeg/picture-rgb-1-2-30.jpg",
		"mjpeg/encoder-lossless-yuvj422p-2.jpg", "mjpeg/encoder-lossless-bgr24-1.jpg", "jpegls/rgb24-0.jls")
}

// TestSegments adds segments to a picture, and examines the properties of the frame.
func TestSegments(t *testing.T) {
	picture := picturetest.Load(t, archive)["mjpeg/encoder-yuvj444p.jpg"]
	// segment returns a marker with its contents.
	segment := func(marker byte, contents string) []byte {
		size := len(contents) + 2
		return append([]byte{0xFF, marker, byte(size >> 8), byte(size)}, contents...)
	}
	// decode returns the frame of the picture with more segments. They come before the header of the picture.
	decode := func(segments ...[]byte) (out avutil.Frame) {
		const header = "\xFF\xC0"
		at := slices.Index(picture, header[1]) - 1
		for ; string(picture[at:at+2]) != header; at++ {
		}
		file := slices.Insert(slices.Clone(picture), at, slices.Concat(segments...)...)
		picturetest.NewStream(t, "mjpeg/new.jpg", file).Decode(t, func(f *avutil.Frame) error {
			out = avutil.Frame{PixelFormat: f.PixelFormat, SampleAspect: f.SampleAspect, Metadata: f.Metadata, SideData: f.SideData, Color: f.Color}
			return nil
		})
		return out
	}

	f := decode(
		segment(0xE0, "JFIF\x00\x01\x02\x00\x00\x04\x00\x03\x00\x00"),
		segment(0xFE, "CS=ITU601"),
		segment(0xE3, "_JPSJPS_\x00\x08\x00\x00\x02\x01"),
		segment(0xE2, "ICC_PROFILE\x00\x02\x02second"),
		segment(0xE2, "ICC_PROFILE\x00\x01\x02first "),
		segment(0xE1, "Exif\x00\x00II*\x00\x08\x00\x00\x00\x01\x00\x12\x01\x03\x00\x01\x00\x00\x00\x06\x00\x00\x00\x00\x00\x00\x00"),
	)
	if want := (avutil.Rational{Num: 4, Den: 3}); f.SampleAspect != want {
		t.Errorf("got the aspect ratio %v", f.SampleAspect)
	}
	if f.PixelFormat != avutil.PixelFormatYUV444P || f.Color.Range != avutil.RangeLimited {
		t.Errorf("got the format %v and the range %v for a picture with limited range", f.PixelFormat, f.Color.Range)
	}
	found := map[string]bool{}
	for _, data := range f.SideData {
		switch data := data.(type) {
		case avcodec.FrameICCProfile:
			found["profile"] = data.Data == "first second"
		case avcodec.FrameStereo3D:
			found["stereo"] = data.Type == avcodec.StereoSideBySide && data.Flags == 1
		case avcodec.FrameDisplayMatrix:
			found["rotation"] = true
		}
	}
	for _, name := range []string{"profile", "stereo", "rotation"} {
		if !found[name] {
			t.Errorf("the %s is not correct: %+v", name, f.SideData)
		}
	}
	if f = decode(segment(0xEE, "Adobe\x00\x64\x00\x00\x00\x00\x00")); f.PixelFormat != avutil.PixelFormatGBRP {
		t.Errorf("got the format %v for a picture without a color transform", f.PixelFormat)
	}
	if f = decode(segment(0xE2, "ICC_PROFILE\x00\x01\x02first")); len(f.SideData) != 0 {
		t.Errorf("got side data from an incomplete profile: %+v", f.SideData)
	}
}
