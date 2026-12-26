// Tests for the names of codecs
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

package isom_test

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// TestCodecString finds the names of codecs. The program ffprobe of FFmpeg gave the name of the AV1 stream.
func TestCodecString(t *testing.T) {
	const (
		sequence = "0a1d040000000400000061780000000a530000035f915f90bbb77e33efe601"
		mainHEVC = "00000001 4201 01 01 60000000 9000 0003 0000 0300 5d a002"
	)
	vp9 := avcodec.Parameters{ID: avcodec.VP9, Width: 320, Height: 240, PixelFormat: avutil.PixelFormatYUV420P10LE}
	for _, c := range []struct {
		stream    avcodec.Parameters
		extradata string
		want      string
	}{
		{avcodec.Parameters{ID: avcodec.AV1}, sequence, "av01.0.00M.08"},
		{avcodec.Parameters{ID: avcodec.AV1}, "81000c00" + sequence, "av01.0.00M.08"},
		{avcodec.Parameters{ID: avcodec.AV1}, "", ""},
		{avcodec.Parameters{ID: avcodec.H264}, "0164001f", "avc1.64001f"},
		{avcodec.Parameters{ID: avcodec.HEVC, Tag: avformat.MakeTag("hvc1")}, mainHEVC, "hvc1.1.6.L93.90"},
		{avcodec.Parameters{ID: avcodec.HEVC}, mainHEVC, ""},
		{avcodec.Parameters{ID: avcodec.VP9, PixelFormat: avutil.PixelNone}, "", "vp9"},
		{vp9, "", "vp09.02.20.10"},
		{avcodec.Parameters{ID: avcodec.Opus}, "", "opus"},
		{avcodec.Parameters{ID: "theora"}, "", ""},
	} {
		var err error
		if c.stream.Extradata, err = hex.DecodeString(strings.ReplaceAll(c.extradata, " ", "")); err != nil {
			t.Fatal(err)
		}
		if got := isom.CodecString(&c.stream, avutil.Rational{Num: 25, Den: 1}); got != c.want {
			t.Errorf("%s %s: got %q, want %q", c.stream.ID, c.extradata, got, c.want)
		}
	}
}
