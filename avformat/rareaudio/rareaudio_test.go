// Tests for the files with rare audio formats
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

package rareaudio_test

import (
	"io"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// files is an archive with small files that have all variants of the formats. A script made them, because FFmpeg has no muxers for the
// formats.
const files = "files.zip"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckArchive(t, files) }

// TestShorten finds the format from the numbers at the start of the stream.
func TestShorten(t *testing.T) {
	padding := strings.Repeat("\x55", 200)
	for _, test := range []struct {
		name, start string
		found       bool
	}{
		// In version 0, the sizes of the numbers are constant. In later versions, the size is before each number.
		{"version 0", "ajkg\x00\x9a", true},
		{"version 2", "ajkg\x02\xcb\x51\x10\x09\x99", true},
		{"unknown type", "ajkg\x02\xe9\xa8\xdc\x48", false},
		{"other mark", "ajkh\x02\xcb\x51\x10\x09\x99", false},
	} {
		in, err := avformat.NewInput(avformat.NewMemoryResource([]byte(test.start+padding)), "", avformat.InputOptions{})
		if found := err == nil && in.Format.Name == "shn"; found != test.found {
			t.Errorf("%s: found = %t, error %v", test.name, found, err)
		}
		if err != nil {
			continue
		}
		size, p := 0, &avcodec.Packet{}
		for err = in.ReadPacket(p); err == nil; err = in.ReadPacket(p) {
			size += len(p.Data)
		}
		if want := len(test.start + padding); test.found && (err != io.EOF || size != want) {
			t.Errorf("%s: %d bytes and the error %v, want %d bytes", test.name, size, err, want)
		}
	}
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { formattest.FuzzArchive(f, files) }

// BenchmarkRead measures the speed of demuxers that change the data of the packets.
func BenchmarkRead(b *testing.B) {
	all := formattest.Archive(b, files)
	for _, name := range []string{"mp3.aa", "big.brstm", "three.aax", "all.laf", "a.vqf", "a.dss"} {
		b.Run(name, func(b *testing.B) { formattest.BenchmarkRead(b, "", all[name]) })
	}
}
