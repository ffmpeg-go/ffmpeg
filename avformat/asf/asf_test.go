// Tests for the ASF format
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

package asf_test

import (
	"crypto/md5"
	"encoding/hex"
	"testing"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avformat/asf"
)

// files lists the files in testdata. FFmpeg made the first file. The others have parts that FFmpeg does not write.
var files = []string{
	"usual.asf",      // Metadata, languages, chapters, and an index.
	"extensions.wmv", // Colors, additional data in the headers of the parts, and the audio of a television recorder.
	"moved.wma",      // Audio data that changes its position, groups of small media objects, pictures and an ID3v2 tag.
	"protected.wmv",  // Encrypted data.
}

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckFiles(t, "", files...) }

// TestWrite copies a file as "ffmpeg -i usual.asf -map 0 -c copy -bitexact -packet_size 600" does it, and compares the checksum.
func TestWrite(t *testing.T) {
	in, packets := formattest.Read(t, "asf", formattest.Load(t, files[0]), nil)
	f := formattest.Copy(in, packets, map[string]string{"packet_size": "600", "fflags": "bitexact"})
	addStreams := f.Setup
	f.Setup = func(out *avformat.Output) {
		addStreams(out)
		out.Metadata.Merge(&in.Metadata)
		out.Metadata.Delete("creation_time")
		out.Metadata.Delete("encoder")
		out.Chapters = in.Chapters
		out.Streams[0].SampleAspect = in.Streams[0].Aspect
	}
	if got := checksum(formattest.Write(t, "asf", f)); got != "b2eca987d4cf086b0b7b3ab72bf4362b" {
		t.Errorf("incorrect file with the checksum %s", got)
	}
}

// checksum returns the MD5 checksum of data.
//
// Parameters:
//   - data: the data.
func checksum(data []byte) string {
	sum := md5.Sum(data)
	return hex.EncodeToString(sum[:])
}

// TestKey decrypts a file. FFmpeg calculated the checksum of its data.
func TestKey(t *testing.T) {
	_, packets := formattest.Read(t, "asf", formattest.Load(t, "protected.wmv"), map[string]string{"cryptokey": "000102030405060708090a0b0c0d0e0f10111213"})
	var data []byte
	for _, p := range packets {
		data = append(data, p.Data...)
	}
	if got := checksum(data); got != "1c0935369321fd8e392f2784c7cb9a09" {
		t.Errorf("incorrect data with the checksum %s", got)
	}
}

// TestSeek goes to a time in files with an index and without an index. The expected times are from FFmpeg.
func TestSeek(t *testing.T) {
	for _, c := range []struct {
		name        string
		time, start int64 // In milliseconds.
	}{
		{"usual.asf", 0, 64}, {"usual.asf", 1500, 64}, {"usual.asf", 2900, 2064}, {"extensions.wmv", 700, 640}, {"moved.wma", 150, 144},
	} {
		in, err := avformat.NewInput(avformat.NewMemoryResource(formattest.Load(t, c.name)), "", avformat.InputOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		s := in.Streams[0]
		for s.Attached() {
			s = in.Streams[s.Index+1]
		}
		if err := in.Seek(s, c.time, avformat.SeekBackward); err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		p := formattest.Next(t, in)
		for p.Stream != s.Index {
			p = formattest.Next(t, in)
		}
		if !p.Key || p.DTS != c.start {
			t.Errorf("%s: a seek operation to %d finds the time %d, not %d", c.name, c.time, p.DTS, c.start)
		}
	}
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	var all [][]byte
	for _, name := range files {
		all = append(all, formattest.Load(f, name))
	}
	formattest.Fuzz(f, "asf", nil, all...)
}

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) { formattest.BenchmarkRead(b, "asf", formattest.Load(b, files[0])) }

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) {
	in, packets := formattest.Read(b, "asf", formattest.Load(b, files[0]), nil)
	formattest.BenchmarkWrite(b, "asf", formattest.Copy(in, packets, nil))
}
