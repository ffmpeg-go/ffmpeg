// Tests for FITS pictures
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

package fits_test

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec/fits"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avformat/fits"
)

// files is an archive with small files that have all variants of the format. A script made them.
const files = "files.zip"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckArchive(t, files) }

// TestWrite writes the pictures in files from the encoder of FFmpeg again. The result must be the same file.
func TestWrite(t *testing.T) {
	archive := formattest.Archive(t, files)
	for _, format := range []avutil.PixelFormat{
		avutil.PixelFormatGRAY8, avutil.PixelFormatGRAY16BE, avutil.PixelFormatGBRP, avutil.PixelFormatGBRP16BE,
		avutil.PixelFormatGBRAP, avutil.PixelFormatGBRAP16BE,
	} {
		name := "enc-" + format.String() + ".fits"
		data := archive[name]
		in, packets := formattest.Read(t, "", data, nil)
		s := in.Streams[0]
		s.PixelFormat, s.Width, s.Height = format, 32, 24 // The decoder finds these properties.
		f := formattest.Copy(in, packets, nil)
		for i := range f.Packets {
			f.Packets[i].Data = f.Packets[i].Data[fits.BlockSize-fits.LineSize:]
		}
		if !bytes.Equal(formattest.Write(t, "fits", f), data) {
			t.Errorf("%s: incorrect file", name)
		}
	}
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { formattest.FuzzArchive(f, files) }

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "", formattest.Archive(b, files)["enc-gray.fits"])
}
