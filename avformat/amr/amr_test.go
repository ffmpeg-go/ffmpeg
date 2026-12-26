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

package amr_test

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// files lists the files in testdata. The packets contain random bytes.
var files = []struct {
	name             string
	raw              string // The format for the packets without the header.
	id               avcodec.ID
	header, channels int // The number of bytes before the first packet, and the number of channels.
}{
	{"nb.amr", "amrnb", "amr_nb", 6, 1},
	{"wb2.amr", "amrwb", "amr_wb", 19, 2},
}

// TestRead reads the files with and without the header. The test does not examine the sizes of the packets, because the parser
// for the codec gives them.
func TestRead(t *testing.T) {
	for _, f := range files {
		file := formattest.Load(t, f.name)
		formattest.Damage(t, "amr", file, nil)
		check := func(format string, data []byte, channels int) {
			in, packets := formattest.Read(t, format, data, nil)
			if s := in.Streams[0]; s.ID != f.id || s.Layout.Channels != channels {
				t.Errorf("%s: got the codec %s with %d channels", f.name, s.ID, s.Layout.Channels)
			}
			var got []byte
			for _, p := range packets {
				got = append(got, p.Data...)
			}
			if !bytes.Equal(got, file[f.header:]) {
				t.Errorf("%s: got %d bytes, want %d equal bytes", f.name, len(got), len(file)-f.header)
			}
		}
		check("", file, f.channels)
		check(f.raw, file[f.header:], 1)
	}
}

// TestProbe finds the format of packets without a header.
func TestProbe(t *testing.T) {
	for _, f := range files {
		file := bytes.Repeat(formattest.Load(t, f.name)[f.header:], 20)
		if in, _ := formattest.Read(t, "", file, nil); in.Streams[0].ID != f.id {
			t.Errorf("%s: got the codec %s", f.raw, in.Streams[0].ID)
		}
	}
}

// TestWrite writes the same file as FFmpeg.
func TestWrite(t *testing.T) {
	formattest.CheckCopy(t, "amr", nil, "nb.amr")
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	formattest.Fuzz(f, "amr", nil, formattest.Load(f, files[0].name))
}

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "amr", formattest.Load(b, files[0].name))
}
