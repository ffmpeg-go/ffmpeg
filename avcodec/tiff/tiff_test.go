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

package tiff

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/exif"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/picturetest"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// archive has small files with all types of pixels and of compression.
const archive = "testdata/pictures.zip"

//go:embed testdata/pictures.txt
var summaries string

// TestPictures compares the decoder with the C version.
func TestPictures(t *testing.T) { picturetest.Check(t, archive, summaries) }

// FuzzPictures decodes damaged pictures.
func FuzzPictures(f *testing.F) { picturetest.Fuzz(f, archive) }

// newRandom returns a random file.
//
// Parameters:
//   - seed: the seed of the random numbers.
func newRandom(seed uint64) []byte {
	format, random := rand.New(rand.NewPCG(seed, 1)), rand.New(rand.NewPCG(seed, 2))
	return []func(format, random *rand.Rand) []byte{newUsual, newYUV, newSensor}[seed%3](format, random)
}

// TestRandom compares random files with the C version. The files are independent, because FFmpeg uses some tags of the file before.
func TestRandom(t *testing.T) {
	for seed := range uint64(120) {
		clip := codectest.NewClip("tiff", "TIFF", 16, 16)
		clip.Packets = [][]byte{newRandom(seed)}
		clip.Compare(t, "-c:v", "tiff", "-cpuflags", "0")
	}
}

// decode decodes one file. The result is nil if there is no picture.
//
// Parameters:
//   - tb: the test.
//   - data: the file.
//   - options: the options of the decoder.
func decode(tb testing.TB, data []byte, options map[string]string) (f *avutil.Frame, err error) {
	tb.Helper()
	descriptor, err := avcodec.FindDecoder("tiff")
	if err != nil {
		tb.Fatal(err)
	}
	decoder, err := avcodec.OpenDecoder(descriptor, &avcodec.Parameters{Type: avcodec.Video, ID: "tiff"}, avutil.Rational{Num: 1, Den: 25}, avutil.NewOptions(options))
	if err != nil {
		tb.Fatal(err)
	}
	defer avcodec.Close(decoder)
	err = decoder.Decode(&avcodec.Packet{Data: data}, func(picture *avutil.Frame) error {
		f = picture.Share()
		return nil
	})
	return f, err
}

// addGray adds the tags of a small gray picture to a file.
//
// Parameters:
//   - f: the file.
//   - width: the width.
func addGray(f *file, width int) {
	f.add(tagWidth, exif.Short, width)
	f.add(tagHeight, exif.Short, 1)
	f.add(tagDepth, exif.Short, 8)
	f.add(tagStripOffsets, exif.Long, f.block(make([]byte, width)))
	f.add(tagStripSizes, exif.Long, width)
	f.add(tagRowsPerStrip, exif.Long, 1)
}

// TestOptions selects one of the pictures in a file.
func TestOptions(t *testing.T) {
	// The first directory has a small copy of the picture. The picture is in the subdirectory. The next directories have the
	// other two pages.
	f := newFile(binary.LittleEndian)
	const position = 1000 // The subdirectory is there.
	addGray(f, 10)
	f.add(tagSubfile, exif.Long, 1)
	f.add(tagSubdirectories, exif.Long, position)
	f.add(tagPageNumber, exif.Short, 0, 3)
	first := f.directory()
	end := len(f.data)
	f.data = append(f.data, make([]byte, position-end)...)
	addGraySubdirectory := func() {
		f.add(tagWidth, exif.Short, 20)
		f.add(tagHeight, exif.Short, 1)
		f.add(tagDepth, exif.Short, 8)
		f.add(tagStripOffsets, exif.Long, position)
		f.add(tagStripSizes, exif.Long, 20)
		f.add(tagRowsPerStrip, exif.Long, 1)
		if at := f.directory(); at != position {
			t.Fatalf("the subdirectory is at %d", at)
		}
	}
	addGraySubdirectory()
	for page := 1; page < 3; page++ {
		addGray(f, 10*page+20)
		f.add(tagPageNumber, exif.Short, page, 3)
		next := f.directory()
		f.link(end, next)
		end = len(f.data)
	}
	data := f.start(first)
	name := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		option, value string
		width         int
	}{{"page", "0", 20}, {"thumbnail", "1", 10}, {"subimage", "1", 20}, {"page", "2", 30}, {"page", "3", 40}} {
		got, err := decode(t, data, map[string]string{test.option: test.value})
		if err != nil || got.Width != test.width {
			t.Errorf("%s %s: the frame is %v, and the error is %v", test.option, test.value, got, err)
		}
	}
	if _, err := decode(t, data, map[string]string{"page": "4"}); err == nil {
		t.Error("there is no error for a page that does not exist")
	}
	for _, test := range [][2]string{{"page", "0"}, {"thumbnail", "1"}, {"page", "3"}} {
		f, err := decode(t, data, map[string]string{test[0]: test[1]})
		if err != nil {
			t.Fatal(err)
		}
		want := reftest.FFmpeg(t, "-f", "tiff_pipe", "-"+test[0], test[1], "-i", name, "-f", "rawvideo", "-")
		if !bytes.Equal(codectest.AppendImage(nil, f), want) {
			t.Errorf("%s %s: the picture is different from that of the C version", test[0], test[1])
		}
	}
}

// TestMetadata makes sure that the frame has the texts and the color profile of a file.
func TestMetadata(t *testing.T) {
	f := newFile(binary.BigEndian)
	addGray(f, 5)
	f.addBytes(0x110, exif.Text, []byte("camera\x00"))
	f.add(tagPageNumber, exif.Short, 4, 7)
	f.addBytes(tagICCProfile, exif.Undefined, []byte("a profile"))
	f.add(tagKeyDirectory, exif.Short, 1, 1, 2, 5,
		1024, 0, 1, 2, 3072, 0, 1, 32767, 3076, 0, 1, 5, 1026, tagTextValues, 4, 1, 2057, tagDoubleValues, 2, 0)
	f.addBytes(tagDoubleValues, exif.Double, make([]byte, 16))
	f.addBytes(tagTextValues, exif.Text, []byte("-abc|"))
	picture, err := decode(t, f.finish(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"model": "camera", "page_number": "    4 /     7", "GeoTIFF_Version": "    1", "GeoTIFF_Key_Revision": "    1.    2",
		"GTModelTypeGeoKey": "ModelTypeGeographic", "ProjectedCSTypeGeoKey": "User-Defined", "ProjLinearUnitsGeoKey": "Unknown-5",
		"GTCitationGeoKey": "abc", "GeogSemiMajorAxisGeoKey": "0, 0",
	} {
		if got, _ := picture.Metadata.Get(key); got != want {
			t.Errorf("%s is %q, want %q", key, got, want)
		}
	}
	if profile, found := avutil.FindFrameData[avcodec.FrameICCProfile](picture.SideData); !found || profile.Data != "a profile" {
		t.Errorf("the ICC profile is %q", profile.Data)
	}
}

// TestErrors makes sure that the decoder does not show pictures for incorrect files.
func TestErrors(t *testing.T) {
	for name, change := range map[string]func(f *file){
		"compression":         func(f *file) { f.add(tagCompression, exif.Short, 99) },
		"LZMA":                func(f *file) { f.add(tagCompression, exif.Long, int(compressionLZMA)) },
		"color model":         func(f *file) { f.add(tagPhotometric, exif.Short, 99) },
		"unsupported colors":  func(f *file) { f.add(tagPhotometric, exif.Short, int(photometricLab)) },
		"YUV with one sample": func(f *file) { f.add(tagPhotometric, exif.Short, int(photometricYUV)) },
		"samples":             func(f *file) { f.add(tagSamples, exif.Short, 6) },
		"many bits":           func(f *file) { f.tags[2].values = f.order.AppendUint16(nil, 200) },
		"tiles":               func(f *file) { f.add(tagTileWidth, exif.Short, 16) },
		"subsampling":         func(f *file) { f.add(tagSubsampling, exif.Short, 0, 1) },
		"pattern":             func(f *file) { f.add(tagSensorPattern, exif.Byte, 3, 3, 3, 3) },
		"pattern size":        func(f *file) { f.add(tagSensorSize, exif.Short, 3, 3) },
		"black level":         func(f *file) { f.add(tagBlackLevel, exif.Short, 1, 2, 3, 4, 5) },
		"white is black": func(f *file) {
			f.add(tagVersion, exif.Byte, 1, 4, 0, 0)
			f.add(tagBlackLevel, exif.Short, 300)
		},
		"palette":       func(f *file) { f.addBytes(tagPalette, exif.Double, make([]byte, 48)) },
		"same tag":      func(f *file) { f.add(tagWidth, exif.Short, 1) },
		"no pixels":     func(f *file) { f.tags = f.tags[:3] },
		"strip size":    func(f *file) { f.tags[4].values = f.order.AppendUint32(nil, 1e6) },
		"rows":          func(f *file) { f.tags[5].values, f.tags[1].values = make([]byte, 4), make([]byte, 2) },
		"profile size":  func(f *file) { f.tags = append(f.tags, fileTag{tagICCProfile, exif.Undefined, 1e6, make([]byte, 4)}) },
		"key directory": func(f *file) { f.add(tagKeyDirectory, exif.Short, 1, 1, 0, 0) },
	} {
		f := newFile(binary.LittleEndian)
		addGray(f, 5)
		change(f)
		if picture, err := decode(t, f.finish(), nil); err == nil || picture != nil {
			t.Errorf("%s: there is no error", name)
		}
	}
	for _, data := range []string{"II+\x00\x08\x00\x00\x00", "XX*\x00\x08\x00\x00\x00", "II*\x00\xff\x00\x00\x00"} {
		if _, err := decode(t, []byte(data), nil); err == nil {
			t.Errorf("there is no error for %q", data)
		}
	}
}
