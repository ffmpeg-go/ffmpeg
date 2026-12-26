// Tests for JPEG files with several pictures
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

package mpf_test

import (
	"crypto/md5"
	"encoding/hex"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avformat/mpf"
)

// files is an archive with small files that have all variants of the format. A script made them.
const files = "files.zip"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckArchive(t, files) }

// TestWrite writes a picture and a gain map in one file. The checksums are those of the files that FFmpeg makes.
func TestWrite(t *testing.T) {
	archive := formattest.Archive(t, files)
	picture := func(name string, stream int) avcodec.Packet {
		return avcodec.Packet{Data: archive["jpeg_mpf/"+name], Stream: stream, Duration: 1, Key: true}
	}
	for _, c := range []struct{ base, gain, sum string }{
		{"src-e.jpg", "src-gx.jpg", "1682307ec230f2f1846bf9265814dd69"}, // The gain map has XMP metadata.
		{"src-x.jpg", "src-gx.jpg", "368f64ad553ba87a2aaae5a4c47387b1"}, // The two pictures have XMP metadata.
		{"src-x.jpg", "src-g.jpg", "f8477d6ab7ef0e015ecc621a81348cdd"},
	} {
		data := formattest.Write(t, "jpeg_mpf", formattest.File{
			Setup: func(out *avformat.Output) {
				rate := avutil.Rational{Num: 1, Den: 25}
				parameters := avcodec.Parameters{Type: avcodec.Video, ID: "mjpeg"}
				base, gain := out.AddStream(parameters, rate), out.AddStream(parameters, rate)
				out.AddGroup(0, &avformat.LayeredVideo{Kind: avformat.LayerGainMap, Enhancement: 1}).AddStreams(base, gain)
			},
			Packets: []avcodec.Packet{picture(c.base, 0), picture(c.gain, 1)},
		})
		sum := md5.Sum(data)
		if got := hex.EncodeToString(sum[:]); got != c.sum {
			t.Errorf("%s with %s: incorrect file with the checksum %s", c.base, c.gain, got)
		}
		in, _ := formattest.Read(t, "", data, nil)
		if len(in.Groups) != 1 {
			t.Errorf("%s with %s: the demuxer does not find the gain map", c.base, c.gain)
		}
	}
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { formattest.FuzzArchive(f, files) }

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "", formattest.Archive(b, files)["gain.jpg"])
}
