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

package apng_test

import (
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avformat/apng"
)

// name is a file that FFmpeg made with the options -plays 2 and -final_delay 1/2.
const name = "plays.apng"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckFiles(t, "", name) }

// TestLoop shows the pictures as frequently as the file tells. The test does not search for the stream information, because
// the demuxer starts again if the search gets to the end of the file. This is also true for FFmpeg.
func TestLoop(t *testing.T) {
	format, err := avformat.DemuxerByName("apng")
	if err != nil {
		t.Fatal(err)
	}
	in, err := avformat.NewInput(avformat.NewMemoryResource(formattest.Load(t, name)), "", avformat.InputOptions{
		Format: format, HeaderOnly: true, Private: map[string]string{"ignore_loop": "0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for range 20 {
		var p avcodec.Packet
		if err := in.ReadPacket(&p); err != nil {
			break
		}
		if len(p.Data) > 0 {
			count++ // As in FFmpeg, there is an empty packet when the file starts again.
		}
	}
	if count != 8 {
		t.Errorf("the file has 4 pictures and 2 repetitions, got %d packets", count)
	}
}

// TestWrite writes the same files as FFmpeg.
func TestWrite(t *testing.T) {
	formattest.CheckCopy(t, "apng", map[string]string{"plays": "2", "final_delay": "1/2"}, name)
}

// TestWriteOne examines that a file with one picture is a usual PNG picture.
func TestWriteOne(t *testing.T) {
	in, packets := formattest.Read(t, "apng", formattest.Load(t, name), nil)
	got := string(formattest.Write(t, "apng", formattest.Copy(in, packets[:1], nil)))
	if strings.Contains(got, "acTL") || strings.Contains(got, "fcTL") || !strings.Contains(got, "IDAT") {
		t.Errorf("got the file %q", got)
	}
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { formattest.Fuzz(f, "apng", nil, formattest.Load(f, name)) }

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) { formattest.BenchmarkRead(b, "apng", formattest.Load(b, name)) }

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) {
	in, packets := formattest.Read(b, "apng", formattest.Load(b, name), nil)
	formattest.BenchmarkWrite(b, "apng", formattest.Copy(in, packets, nil))
}
